package utils

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"text/template/parse"
	"time"

	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"golang.org/x/crypto/ssh"
	"nemith.io/netconf"
	ncssh "nemith.io/netconf/transport/ssh"
)

// netconfLog is the component-tagged logger for NETCONF events.
var netconfLog = logging.Component("netconf")

// netconfLibLog receives the records of the netconf library at DEBUG. The
// library logs a WARN at the end of every session; this package logs the outcome.
var netconfLibLog = slog.New(debugHandler{netconfLog.Handler()})

// debugHandler passes every record on at DEBUG.
type debugHandler struct{ slog.Handler }

func (h debugHandler) Enabled(ctx context.Context, _ slog.Level) bool {
	return h.Handler.Enabled(ctx, slog.LevelDebug)
}

func (h debugHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Level = slog.LevelDebug
	return h.Handler.Handle(ctx, r)
}

func (h debugHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return debugHandler{h.Handler.WithAttrs(attrs)}
}

func (h debugHandler) WithGroup(name string) slog.Handler {
	return debugHandler{h.Handler.WithGroup(name)}
}

// netconfTransport lets the session's receive loop and Session.Close both close the transport, and
// never closes during a write: the library does both at once, and ssh.Channel does not synchronize CloseWrite with Write.
type netconfTransport struct {
	*ncssh.Transport
	// writeMu is held from MsgWriter until the writer closes, and during Close. A closed client ends a stalled write.
	writeMu sync.Mutex
	closed  bool
	once    sync.Once
	err     error
}

func (t *netconfTransport) Close() error {
	t.once.Do(func() {
		t.writeMu.Lock()
		defer t.writeMu.Unlock()
		t.closed = true
		t.err = t.Transport.Close()
	})
	return t.err
}

// MsgWriter returns a writer that holds off Close until it closes. It fails after Close.
func (t *netconfTransport) MsgWriter() (io.WriteCloser, error) {
	t.writeMu.Lock()
	if t.closed {
		t.writeMu.Unlock()
		return nil, net.ErrClosed
	}
	w, err := t.Transport.MsgWriter()
	if err != nil {
		t.writeMu.Unlock()
		return nil, err
	}
	return &netconfMsgWriter{WriteCloser: w, unlock: t.writeMu.Unlock}, nil
}

// netconfMsgWriter releases the write lock of its transport when it closes.
type netconfMsgWriter struct {
	io.WriteCloser
	unlock func()
}

func (w *netconfMsgWriter) Close() error {
	defer w.unlock()
	return w.WriteCloser.Close()
}

// netconfLogAt emits a structured record at lvl for a NETCONF event.
func netconfLogAt(lvl slog.Level, msg string, router *RouterConfig, extra ...slog.Attr) {
	attrs := routerAttrs(router)
	attrs = append(attrs, extra...)
	netconfLog.LogAttrs(context.Background(), lvl, msg, attrs...)
}

// netconfTimeout bounds each RPC. An SR OS traceroute with all probes lost takes 30 hops x 3 probes x 5s = 7.5 min.
var netconfTimeout = 10 * time.Minute

// netconfSetupTimeout bounds the subsystem request and the hello exchange.
var netconfSetupTimeout = netconf.DefaultHelloTimeout

// netconfCloseTimeout bounds the close-session RPC.
var netconfCloseTimeout = 10 * time.Second

// netconfSampleCommands are rendered at load time to check the RPC template.
// Two distinct commands reject an RPC that hard-codes one of them.
var netconfSampleCommands = [2]string{`show "<&>" 'x'`, `show "<&>" 'y'`}

// NetconfSpec describes how a template runs its commands over NETCONF.
type NetconfSpec struct {
	// RPC renders the body of the <rpc> element for one command.
	RPC *template.Template
	// Output is the local name of the reply elements that hold the command output.
	Output string
	// Error is the local name of the reply elements that hold a command error, or empty.
	Error string
}

// NewNetconfSpec parses the RPC template and checks that it renders
// well-formed XML that contains the command. errElem is optional.
func NewNetconfSpec(rpc, output, errElem string) (*NetconfSpec, error) {
	if rpc == "" {
		return nil, errors.New("netconf.rpc is required")
	}
	if output == "" {
		return nil, errors.New("netconf.output is required")
	}
	if err := checkLocalName("netconf.output", output); err != nil {
		return nil, err
	}
	if errElem != "" {
		if err := checkLocalName("netconf.error", errElem); err != nil {
			return nil, err
		}
	}
	if errElem == output {
		return nil, errors.New("netconf.error must name another element than netconf.output")
	}
	tpl, err := template.New("netconf.rpc").Parse(rpc)
	if err != nil {
		return nil, fmt.Errorf("netconf.rpc: %w", err)
	}
	if err := checkActions(tpl.Tree.Root); err != nil {
		return nil, err
	}
	spec := &NetconfSpec{RPC: tpl, Output: output, Error: errElem}
	for i, cmd := range netconfSampleCommands {
		body, err := spec.Render(cmd)
		if err != nil {
			return nil, fmt.Errorf("netconf.rpc: %w", err)
		}
		if err := checkXML(body); err != nil {
			return nil, fmt.Errorf("netconf.rpc is not a single well-formed XML element: %w", err)
		}
		inText, inCDATA, inComment := commandPlaces(body, cmd)
		if inCDATA {
			return nil, errors.New("netconf.rpc puts {{.Command}} inside CDATA, where its XML escapes reach the device as written")
		}
		if inComment {
			return nil, errors.New("netconf.rpc puts {{.Command}} inside an XML comment, where a -- in the command breaks the XML")
		}
		if !inText || strings.Contains(body, xmlEscape(netconfSampleCommands[1-i])) {
			return nil, errors.New("netconf.rpc does not use {{.Command}} in element text")
		}
	}
	return spec, nil
}

// checkActions reports an error when the template has an action other than
// {{.Command}}: a function, pipeline or variable can change the command where
// commandPlaces does not find it.
func checkActions(root *parse.ListNode) error {
	for _, n := range root.Nodes {
		switch n := n.(type) {
		case *parse.TextNode, *parse.CommentNode:
			continue
		case *parse.ActionNode:
			if len(n.Pipe.Decl) == 0 && len(n.Pipe.Cmds) == 1 && len(n.Pipe.Cmds[0].Args) == 1 {
				if f, ok := n.Pipe.Cmds[0].Args[0].(*parse.FieldNode); ok && len(f.Ident) == 1 && f.Ident[0] == "Command" {
					continue
				}
			}
		}
		return fmt.Errorf("netconf.rpc may use only {{.Command}}, not %s", n)
	}
	return nil
}

// commandPlaces reports whether cmd occurs in the element text of the
// well-formed body, and whether its escaped form occurs inside a CDATA section
// or a comment. The decoder returns each CDATA section as its own CharData
// token, other text unescaped, and comments as written.
func commandPlaces(body, cmd string) (inText, inCDATA, inComment bool) {
	d := xml.NewDecoder(strings.NewReader(body))
	for {
		start := d.InputOffset()
		tok, err := d.RawToken()
		if err != nil {
			return inText, inCDATA, inComment
		}
		switch t := tok.(type) {
		case xml.CharData:
			if strings.HasPrefix(body[start:d.InputOffset()], "<![CDATA[") {
				inCDATA = inCDATA || strings.Contains(string(t), xmlEscape(cmd))
			} else {
				inText = inText || strings.Contains(string(t), cmd)
			}
		case xml.Comment:
			inComment = inComment || strings.Contains(string(t), xmlEscape(cmd))
		}
	}
}

// checkLocalName reports an error when name is not an XML local name without
// a prefix: netconfOutput compares it with the local name of reply elements.
func checkLocalName(field, name string) error {
	var elem struct{ XMLName xml.Name }
	if err := xml.Unmarshal([]byte("<"+name+"/>"), &elem); err != nil || strings.Contains(name, ":") || elem.XMLName.Local != name {
		return fmt.Errorf("%s must be an XML local name without a prefix: %q", field, name)
	}
	return nil
}

// Render returns the RPC body for cmd. The command is XML-escaped before it
// is inserted as {{.Command}}.
func (n *NetconfSpec) Render(cmd string) (string, error) {
	var buf strings.Builder
	if err := n.RPC.Execute(&buf, struct{ Command string }{xmlEscape(cmd)}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func xmlEscape(s string) string {
	var b strings.Builder
	// A strings.Builder never returns a write error.
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// checkXML reports an error when s is not well-formed or does not hold
// exactly one top-level element: an <rpc> carries one operation (RFC 6241 4.1).
func checkXML(s string) error {
	d := xml.NewDecoder(strings.NewReader(s))
	depth, elements, outsideText := 0, 0, false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				elements++
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				outsideText = true
			}
		case xml.ProcInst:
			if strings.EqualFold(t.Target, "xml") {
				return errors.New("an XML declaration, which is not allowed inside <rpc>")
			}
		}
	}
	if elements == 0 {
		return errors.New("no XML element")
	}
	if elements > 1 {
		return fmt.Errorf("%d top-level elements, the <rpc> body must hold one top-level element", elements)
	}
	if outsideText {
		return errors.New("text outside the top-level element")
	}
	return nil
}

// netconfOutput collects the text of the reply elements named local, and of
// those named errLocal when it is set.
type netconfOutput struct {
	local    string
	errLocal string
	maxBytes int
	found    bool
	text     strings.Builder
	errText  strings.Builder
}

// decodeNetconfTokens walks an <rpc-reply> XML token stream from depth until the
// matching end tag, forwarding text inside elements named local to onText,
// capturing netconf.RPCError elements at depth 0, and collecting errLocal text.
func decodeNetconfTokens(d *xml.Decoder, depth int, local, errLocal string, maxBytes int, onText func([]byte) error) (found bool, rpcErrs netconf.RPCErrors, errText string, err error) {
	var (
		inside, insideErr int
		totalBytes        int
		errBuf            strings.Builder
	)
	for {
		tok, terr := d.Token()
		if terr != nil {
			return found, rpcErrs, errBuf.String(), terr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 && t.Name.Local == "rpc-error" && (t.Name.Space == "" || t.Name.Space == netconf.NetconfNamespace) {
				var rpcErr netconf.RPCError
				if derr := d.DecodeElement(&rpcErr, &t); derr != nil {
					return found, rpcErrs, errBuf.String(), derr
				}
				if rpcErr.Severity == netconf.SevError {
					rpcErrs = append(rpcErrs, rpcErr)
				}
				continue
			}
			depth++
			if inside == 0 && t.Name.Local == local {
				inside = depth
				found = true
			}
			if insideErr == 0 && errLocal != "" && t.Name.Local == errLocal {
				insideErr = depth
				if errBuf.Len() > 0 {
					errBuf.WriteByte('\n')
				}
			}
		case xml.EndElement:
			if depth == 0 {
				return found, rpcErrs, errBuf.String(), nil
			}
			if depth == inside {
				inside = 0
			}
			if depth == insideErr {
				insideErr = 0
			}
			depth--
		case xml.CharData:
			if len(t) == 0 {
				continue
			}
			if inside > 0 {
				if maxBytes > 0 && totalBytes+len(t) > maxBytes {
					return found, rpcErrs, errBuf.String(), errOutputTooLarge
				}
				totalBytes += len(t)
				if err := onText(t); err != nil {
					return found, rpcErrs, errBuf.String(), err
				}
			}
			if insideErr > 0 {
				errLimit := maxBytes
				if errLimit <= 0 {
					errLimit = 64 << 10
				}
				if errBuf.Len()+len(t) > errLimit {
					return found, rpcErrs, errBuf.String(), errOutputTooLarge
				}
				errBuf.Write(t)
			}
		}
	}
}

// UnmarshalXML walks the <rpc-reply> and keeps the character data inside
// each element named o.local or o.errLocal, at any depth and with any namespace.
func (o *netconfOutput) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error {
	found, _, errText, err := decodeNetconfTokens(d, 0, o.local, o.errLocal, o.maxBytes, func(b []byte) error {
		o.text.Write(b)
		return nil
	})
	if found {
		o.found = true
	}
	if errText != "" {
		o.errText.WriteString(errText)
	}
	return err
}

// touchReader invokes touch whenever the underlying Read yields one or more bytes.
type touchReader struct {
	r     io.Reader
	touch func()
}

// Read delegates to r and records forward progress when bytes arrive.
func (t *touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 && t.touch != nil {
		t.touch()
	}
	return n, err
}

// netconfOnClientStream runs one RPC per command over a new NETCONF session on
// client. When streaming is true, RPCs stream output chunks incrementally with
// uncapped size and a sliding idle-read timeout; otherwise each RPC is bounded
// by command_timeout and maxSSHOutputBytes.
func netconfSessionResult(err error) string {
	switch {
	case errors.Is(err, errs.ExecTimeout):
		return "timeout"
	case errors.Is(err, errs.ExecCanceled):
		return "canceled"
	default:
		return "hello_failed"
	}
}

func netconfOnClientStream(ctx context.Context, client *ssh.Client, router *RouterConfig, spec *NetconfSpec, cmd []string, streaming bool, onChunk func(cmdIndex int, chunk []byte) error) error {
	rname := routerMetricName(router)
	start := time.Now()
	dl := &netconfDeadlines{ctx: ctx, client: client}
	// The subsystem request has no context, so one deadline covers it and the hello.
	_, setupDone := dl.start(netconfSetupTimeout)
	tr, err := ncssh.NewTransport(client)
	if err != nil {
		setupDone()
		mapped := dl.failure(err)
		res := "subsystem_failed"
		if errors.Is(mapped, errs.ExecTimeout) {
			res = "timeout"
		} else if errors.Is(mapped, errs.ExecCanceled) {
			res = "canceled"
		}
		metrics.RecordNetconfSession(rname, res, time.Since(start))
		netconfLogAt(execLogLevel(ctx), "netconf subsystem failed", router, slog.Any("err", err))
		return mapped
	}
	sess, err := netconf.NewSession(&netconfTransport{Transport: tr}, netconf.WithLogger(netconfLibLog), netconf.WithHelloTimeout(0))
	setupDone()
	if err != nil {
		mapped := dl.failure(err)
		metrics.RecordNetconfSession(rname, netconfSessionResult(mapped), time.Since(start))
		netconfLogAt(execLogLevel(ctx), "netconf hello failed", router, slog.Any("err", err))
		return mapped
	}
	metrics.RecordNetconfSession(rname, "ok", time.Since(start))
	netconfLogAt(slog.LevelDebug, "netconf session open", router,
		slog.Uint64("session_id", sess.SessionID()),
		slog.Duration("duration", time.Since(start)))
	defer func() {
		closeCtx, done := dl.start(netconfCloseTimeout)
		defer done()
		if dl.clientClosed.Load() {
			// A closed client cannot answer: the library skips the send and the wait for a canceled context.
			var cancel context.CancelFunc
			closeCtx, cancel = context.WithCancel(closeCtx)
			cancel()
		}
		if err := sess.Close(closeCtx); err != nil {
			netconfLogAt(slog.LevelDebug, "netconf session close failed", router, slog.Any("err", err))
		}
	}()

	for i, c := range cmd {
		if err := netconfCommandStream(dl, sess, router, spec, i, c, streaming, onChunk); err != nil {
			return err
		}
	}
	return nil
}

// netconfOnClient opens a NETCONF session on client, runs one RPC per
// command in order and closes the session.
func netconfOnClient(ctx context.Context, client *ssh.Client, router *RouterConfig, spec *NetconfSpec, cmd []string) ([]string, error) {
	ret := make([]string, len(cmd))
	var bufs []strings.Builder
	bufs = make([]strings.Builder, len(cmd))
	err := netconfOnClientStream(ctx, client, router, spec, cmd, false, func(cmdIndex int, chunk []byte) error {
		bufs[cmdIndex].Write(chunk)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range bufs {
		ret[i] = bufs[i].String()
	}
	return ret, nil
}

// netconfDeadlines closes client when a deadline or the caller's context ends. The
// library reads the rest of a reply without its context, so only a closed client ends a stalled reply.
type netconfDeadlines struct {
	// ctx is the caller's context.
	ctx    context.Context
	client *ssh.Client
	// clientClosed is set when a deadline or ctx closed the client.
	clientClosed atomic.Bool
}

// closeClient marks the deadlines client closed and closes the underlying SSH client.
func (n *netconfDeadlines) closeClient() {
	n.clientClosed.Store(true)
	if n.client != nil {
		n.client.Close()
	}
}

// start returns a context that ends after d or with n.ctx. Call done once to stop
// the deadline; when the context ended, done waits until the client is closed.
func (n *netconfDeadlines) start(d time.Duration) (ctx context.Context, done func()) {
	ctx, cancel := context.WithTimeout(n.ctx, d)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		n.closeClient()
		close(closed)
	})
	return ctx, func() {
		if !stop() {
			<-closed
		}
		cancel()
	}
}

// watchStream returns a context guarded by a sliding idle timeout and a hard
// wall-clock ceiling, closing client if the context ends.
func (n *netconfDeadlines) watchStream(idleTimeout, maxDuration time.Duration) (ctx context.Context, wd *streamWatchdog, done func()) {
	execCtx, cancel, wd := newStreamWatchdog(n.ctx, idleTimeout, maxDuration)
	closed := make(chan struct{})
	stop := context.AfterFunc(execCtx, func() {
		n.closeClient()
		close(closed)
	})
	return execCtx, wd, func() {
		wd.Stop()
		if !stop() {
			<-closed
		}
		cancel(nil)
	}
}

// failure returns the error of ctx when the caller's context ended, errs.ExecTimeout when err is a
// context deadline or a deadline closed the client, else errs.ExecFailed.
func (n *netconfDeadlines) failure(err error) error {
	return n.failureCtx(n.ctx, err)
}

// failureCtx maps err against both n.ctx and rpcCtx so watchdog timeouts resolve deterministically.
func (n *netconfDeadlines) failureCtx(rpcCtx context.Context, err error) error {
	if n.ctx.Err() != nil {
		return callerError(n.ctx)
	}
	if isExecTimeout(rpcCtx) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errs.ExecTimeout) || n.clientClosed.Load() {
		return errs.ExecTimeout
	}
	return errs.ExecFailed
}

func netconfModeLabel(streaming bool) string {
	if streaming {
		return "stream"
	}
	return "buffered"
}

func netconfMappedResult(mapped error) string {
	switch {
	case errors.Is(mapped, errs.ExecTimeout):
		return "timeout"
	case errors.Is(mapped, errs.ExecCanceled):
		return "canceled"
	default:
		return "transport_error"
	}
}

// netconfCommandStream executes one NETCONF command and streams output chunks
// incrementally via onChunk using buffered or streaming timeout/size rules.
func netconfCommandStream(dl *netconfDeadlines, sess *netconf.Session, router *RouterConfig, spec *NetconfSpec, i int, c string, streaming bool, onChunk func(cmdIndex int, chunk []byte) error) error {
	rname := routerMetricName(router)
	mode := netconfModeLabel(streaming)
	// An RPC can succeed while its deadline closes the client: the next RPC would report a transport error, not the deadline.
	if dl.clientClosed.Load() || dl.ctx.Err() != nil {
		mapped := dl.failure(nil)
		metrics.RecordNetconfRPC(rname, mode, netconfMappedResult(mapped), 0, 0)
		netconfLogAt(execLogLevel(dl.ctx), "netconf client closed before the rpc", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c))
		return mapped
	}
	netconfLogAt(slog.LevelDebug, "netconf rpc start", router,
		slog.Int("cmd_index", i),
		slog.String("cmd", c))
	rpcStart := time.Now()
	body, err := spec.Render(c)
	if err != nil {
		metrics.RecordNetconfRPC(rname, mode, "render_failed", time.Since(rpcStart), 0)
		netconfLogAt(slog.LevelError, "netconf rpc render failed", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c),
			slog.Any("err", err))
		return errs.ExecFailed
	}
	var (
		ctx      context.Context
		wd       *streamWatchdog
		done     func()
		maxBytes = maxSSHOutputBytes
	)
	if streaming {
		ctx, wd, done = dl.watchStream(router.commandTimeout(netconfTimeout), streamMaxDuration)
		maxBytes = 0
	} else {
		ctx, done = dl.start(router.commandTimeout(netconfTimeout))
	}
	defer done()

	msg, err := sess.Do(ctx, netconf.NewRPC(body))
	if err != nil {
		dur := time.Since(rpcStart)
		mapped := dl.failureCtx(ctx, err)
		metrics.RecordNetconfRPC(rname, mode, netconfMappedResult(mapped), dur, 0)
		if streaming && errors.Is(mapped, errs.ExecTimeout) {
			metrics.RecordStreamWatchdogTimeout(rname, "netconf", timeoutReason(wd))
		}
		netconfLogAt(execLogLevel(dl.ctx), "netconf rpc failed", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c),
			slog.Duration("duration", dur),
			slog.Any("err", err))
		return mapped
	}

	var r io.Reader = msg
	if wd != nil {
		wd.Touch()
		r = &touchReader{r: msg, touch: wd.Touch}
	}

	pending := make([]byte, 0, sshStreamChunkSize)
	var (
		totalBytes int
		hadOutput  bool
		lastByte   byte
		cbErr      error
	)
	emit := func(data []byte) error {
		if len(data) == 0 || onChunk == nil {
			return nil
		}
		cp := make([]byte, len(data))
		copy(cp, data)
		if wd != nil {
			wd.PauseIdle()
			defer wd.ResumeIdle()
		}
		if err := onChunk(i, cp); err != nil {
			cbErr = err
			return err
		}
		return nil
	}

	d := xml.NewDecoder(r)
	var rootFound bool
	for {
		tok, terr := d.Token()
		if terr != nil {
			err = terr
			break
		}
		if _, ok := tok.(xml.StartElement); ok {
			rootFound = true
			break
		}
	}
	var (
		found   bool
		rpcErrs netconf.RPCErrors
		errText string
	)
	if err == nil && rootFound {
		found, rpcErrs, errText, err = decodeNetconfTokens(d, 0, spec.Output, spec.Error, maxBytes, func(data []byte) error {
			totalBytes += len(data)
			hadOutput = true
			lastByte = data[len(data)-1]
			pending = append(pending, data...)
			if nl := bytes.LastIndexByte(pending, '\n'); nl >= 0 {
				if err := emit(pending[:nl+1]); err != nil {
					return err
				}
				rem := copy(pending, pending[nl+1:])
				pending = pending[:rem]
			}
			if len(pending) >= sshStreamChunkSize {
				if err := emit(pending); err != nil {
					return err
				}
				pending = pending[:0]
			}
			return nil
		})
	}
	if err == nil && len(pending) > 0 {
		err = emit(pending)
		pending = pending[:0]
	}

	if err != nil {
		// Map the failure before closing the client so cleanup does not misclassify
		// a decode or callback error as a timeout via clientClosed.
		dur := time.Since(rpcStart)
		var mappedErr error
		var resLabel string
		if cbErr != nil {
			mappedErr = cbErr
			resLabel = "transport_error"
		} else if errors.Is(err, errOutputTooLarge) {
			mappedErr = errs.ExecFailed
			resLabel = "output_too_large"
		} else {
			mappedErr = dl.failureCtx(ctx, err)
			resLabel = netconfMappedResult(mappedErr)
			if streaming && errors.Is(mappedErr, errs.ExecTimeout) {
				metrics.RecordStreamWatchdogTimeout(rname, "netconf", timeoutReason(wd))
			}
		}
		metrics.RecordNetconfRPC(rname, mode, resLabel, dur, totalBytes)
		// Closing client before msg.Close prevents nemith.io/netconf's chunkedReader
		// from draining the remainder of an aborted or timed-out reply.
		dl.closeClient()
		_ = msg.Close()
		if cbErr != nil {
			return mappedErr
		}
		attrs := []slog.Attr{
			slog.Int("cmd_index", i),
			slog.String("cmd", c),
			slog.Duration("duration", dur),
			slog.Any("err", err),
		}
		if reason := wd.Reason(); reason != "" {
			attrs = append(attrs, slog.String("timeout_reason", reason))
		}
		netconfLogAt(execLogLevel(dl.ctx), "netconf rpc failed", router, attrs...)
		return mappedErr
	}
	if cerr := msg.Close(); cerr != nil {
		dur := time.Since(rpcStart)
		dl.closeClient()
		mappedErr := dl.failureCtx(ctx, cerr)
		metrics.RecordNetconfRPC(rname, mode, netconfMappedResult(mappedErr), dur, totalBytes)
		if streaming && errors.Is(mappedErr, errs.ExecTimeout) {
			metrics.RecordStreamWatchdogTimeout(rname, "netconf", timeoutReason(wd))
		}
		attrs := []slog.Attr{
			slog.Int("cmd_index", i),
			slog.String("cmd", c),
			slog.Duration("duration", dur),
			slog.Any("err", cerr),
		}
		if reason := wd.Reason(); reason != "" {
			attrs = append(attrs, slog.String("timeout_reason", reason))
		}
		netconfLogAt(execLogLevel(dl.ctx), "netconf rpc failed", router, attrs...)
		return mappedErr
	}
	if len(rpcErrs) > 0 {
		metrics.RecordNetconfRPC(rname, mode, "rpc_error", time.Since(rpcStart), totalBytes)
		for _, e := range rpcErrs {
			netconfLogAt(slog.LevelError, "netconf rpc-error", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.String("error_tag", string(e.Tag)),
				slog.String("error_message", truncate(e.Message, 512)))
		}
		return errs.ExecFailed
	}
	if !found {
		metrics.RecordNetconfRPC(rname, mode, "no_output", time.Since(rpcStart), totalBytes)
		netconfLogAt(slog.LevelError, "netconf reply has no output element", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c),
			slog.String("output", spec.Output))
		return errs.ExecFailed
	}
	dur := time.Since(rpcStart)
	netconfLogAt(slog.LevelDebug, "netconf rpc ok", router,
		slog.Int("cmd_index", i),
		slog.Duration("duration", dur),
		slog.Int("output_bytes", totalBytes))

	msgText := strings.TrimSpace(errText)
	if msgText == "" {
		metrics.RecordNetconfRPC(rname, mode, "ok", dur, totalBytes)
		return nil
	}
	metrics.RecordNetconfRPC(rname, mode, "command_error_text", dur, totalBytes)
	netconfLogAt(slog.LevelWarn, "netconf command error", router,
		slog.Int("cmd_index", i),
		slog.String("cmd", c),
		slog.String("error_message", truncate(msgText, 512)))
	var suffix strings.Builder
	if hadOutput && lastByte != '\n' {
		suffix.WriteByte('\n')
	}
	suffix.WriteString(msgText)
	suffix.WriteByte('\n')
	if onChunk != nil {
		if wd != nil {
			wd.PauseIdle()
		}
		err := onChunk(i, []byte(suffix.String()))
		if wd != nil {
			wd.ResumeIdle()
		}
		if err != nil {
			dl.closeClient()
			return err
		}
	}
	return nil
}

// netconfCommand runs one command and returns the text of its output elements.
func netconfCommand(dl *netconfDeadlines, sess *netconf.Session, router *RouterConfig, spec *NetconfSpec, i int, c string, useTimeout bool) (string, error) {
	var buf strings.Builder
	if err := netconfCommandStream(dl, sess, router, spec, i, c, !useTimeout, func(_ int, chunk []byte) error {
		buf.Write(chunk)
		return nil
	}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// NetconfExec runs each command as one NETCONF RPC in a new session on a new
// SSH connection and returns the per-command output in order. It uses the
// same authentication as [SSHExec]. The pool limits the open connections,
// but no connection is reused: SR OS drops it after close-session. The
// device hostname must point at the NETCONF port (usually 830). Failures
// are returned as the coarse [errs] sentinels. When ctx ends, the connection
// closes and the request ends with [errs.ExecCanceled] or [errs.ExecTimeout].
func NetconfExec(ctx context.Context, router *RouterConfig, spec *NetconfSpec, cmd []string) ([]string, error) {
	return withSSHClient(ctx, router, len(cmd), false, func(client *ssh.Client) ([]string, error) {
		return netconfOnClient(ctx, client, router, spec, cmd)
	})
}

// NetconfExecStream runs each command as one NETCONF RPC in a new session and
// invokes onChunk incrementally as XML reply output arrives, without an output
// byte cap. The router's command_timeout (default netconfTimeout) acts as a
// sliding idle-read timeout bounded overall by streamMaxDuration or caller
// cancellation.
func NetconfExecStream(ctx context.Context, router *RouterConfig, spec *NetconfSpec, cmd []string, onChunk func(cmdIndex int, chunk []byte) error) error {
	_, err := withSSHClient(ctx, router, len(cmd), false, func(client *ssh.Client) ([]string, error) {
		return nil, netconfOnClientStream(ctx, client, router, spec, cmd, true, onChunk)
	})
	return err
}
