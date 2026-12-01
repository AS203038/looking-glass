package bmp

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type mockRedisServer struct {
	ln     net.Listener
	client *redis.Client

	mu      sync.Mutex
	strings map[string]string
	hashes  map[string]map[string]string
	sets    map[string]map[string]struct{}
	expiry  map[string]time.Time
}

func newMockRedisServer(t *testing.T) *mockRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("mock redis listen: %v", err)
	}
	s := &mockRedisServer{
		ln:      ln,
		strings: make(map[string]string),
		hashes:  make(map[string]map[string]string),
		sets:    make(map[string]map[string]struct{}),
		expiry:  make(map[string]time.Time),
	}
	go s.serve()
	s.client = redis.NewClient(&redis.Options{
		Addr:     ln.Addr().String(),
		Protocol: 2,
	})
	t.Cleanup(func() {
		_ = s.client.Close()
		_ = s.ln.Close()
	})
	return s
}

func (s *mockRedisServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *mockRedisServer) handleConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	bw := bufio.NewWriter(c)
	for {
		args, err := readMockRESPArray(br)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		resp := s.exec(args)
		if _, werr := bw.WriteString(resp); werr != nil {
			return
		}
		if br.Buffered() == 0 {
			if ferr := bw.Flush(); ferr != nil {
				return
			}
		}
	}
}

func readMockRESPArray(br *bufio.Reader) ([]string, error) {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "*") {
			return strings.Fields(line), nil
		}
		n, err := strconv.Atoi(line[1:])
		if err != nil || n < 0 {
			return nil, nil
		}
		args := make([]string, 0, n)
		for i := 0; i < n; i++ {
			szLine, err := br.ReadString('\n')
			if err != nil {
				return nil, err
			}
			szLine = strings.TrimRight(szLine, "\r\n")
			sz, err := strconv.Atoi(strings.TrimPrefix(szLine, "$"))
			if err != nil || sz < 0 {
				args = append(args, "")
				continue
			}
			buf := make([]byte, sz+2)
			if _, err := io.ReadFull(br, buf); err != nil {
				return nil, err
			}
			args = append(args, string(buf[:sz]))
		}
		return args, nil
	}
}

func respBulk(v string) string {
	return fmt.Sprintf("$%d\r\n%s\r\n", len(v), v)
}

func respArray(items []string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("*%d\r\n", len(items)))
	for _, it := range items {
		sb.WriteString(respBulk(it))
	}
	return sb.String()
}

func (s *mockRedisServer) evictIfExpiredLocked(key string) {
	exp, ok := s.expiry[key]
	if ok && !exp.IsZero() && time.Now().After(exp) {
		delete(s.expiry, key)
		delete(s.strings, key)
		delete(s.hashes, key)
		delete(s.sets, key)
	}
}

func (s *mockRedisServer) keyExistsLocked(key string) bool {
	s.evictIfExpiredLocked(key)
	if _, ok := s.strings[key]; ok {
		return true
	}
	if h, ok := s.hashes[key]; ok && len(h) > 0 {
		return true
	}
	if st, ok := s.sets[key]; ok && len(st) > 0 {
		return true
	}
	return false
}

func (s *mockRedisServer) exec(args []string) string {
	cmd := strings.ToLower(args[0])
	s.mu.Lock()
	defer s.mu.Unlock()

	switch cmd {
	case "hello":
		return "-ERR unknown command\r\n"
	case "ping":
		return "+PONG\r\n"
	case "client", "setinfo":
		return "+OK\r\n"
	case "set":
		if len(args) < 3 {
			return "-ERR wrong number of arguments\r\n"
		}
		key, val := args[1], args[2]
		s.strings[key] = val
		delete(s.expiry, key)
		for i := 3; i < len(args); i++ {
			opt := strings.ToUpper(args[i])
			if (opt == "EX" || opt == "PX") && i+1 < len(args) {
				n, err := strconv.ParseInt(args[i+1], 10, 64)
				if err == nil && n > 0 {
					if opt == "EX" {
						s.expiry[key] = time.Now().Add(time.Duration(n) * time.Second)
					} else {
						s.expiry[key] = time.Now().Add(time.Duration(n) * time.Millisecond)
					}
				}
				i++
			}
		}
		return "+OK\r\n"
	case "get":
		if len(args) < 2 {
			return "$-1\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		val, ok := s.strings[key]
		if !ok {
			return "$-1\r\n"
		}
		return respBulk(val)
	case "del":
		deleted := 0
		for _, k := range args[1:] {
			if s.keyExistsLocked(k) {
				deleted++
			}
			delete(s.strings, k)
			delete(s.hashes, k)
			delete(s.sets, k)
			delete(s.expiry, k)
		}
		return fmt.Sprintf(":%d\r\n", deleted)
	case "exists":
		count := 0
		for _, k := range args[1:] {
			if s.keyExistsLocked(k) {
				count++
			}
		}
		return fmt.Sprintf(":%d\r\n", count)
	case "expire":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		if !s.keyExistsLocked(key) {
			return ":0\r\n"
		}
		sec, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return ":0\r\n"
		}
		s.expiry[key] = time.Now().Add(time.Duration(sec) * time.Second)
		return ":1\r\n"
	case "pexpire":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		if !s.keyExistsLocked(key) {
			return ":0\r\n"
		}
		ms, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return ":0\r\n"
		}
		s.expiry[key] = time.Now().Add(time.Duration(ms) * time.Millisecond)
		return ":1\r\n"
	case "persist":
		if len(args) < 2 {
			return ":0\r\n"
		}
		key := args[1]
		if _, ok := s.expiry[key]; ok {
			delete(s.expiry, key)
			return ":1\r\n"
		}
		return ":0\r\n"
	case "ttl":
		if len(args) < 2 {
			return ":-2\r\n"
		}
		key := args[1]
		if !s.keyExistsLocked(key) {
			return ":-2\r\n"
		}
		exp, ok := s.expiry[key]
		if !ok {
			return ":-1\r\n"
		}
		rem := int64(time.Until(exp).Seconds())
		if rem < 0 {
			rem = 0
		}
		return fmt.Sprintf(":%d\r\n", rem)
	case "hset":
		if len(args) < 4 {
			return "-ERR wrong number of arguments\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		h := s.hashes[key]
		if h == nil {
			h = make(map[string]string)
			s.hashes[key] = h
		}
		added := 0
		for i := 2; i+1 < len(args); i += 2 {
			if _, existed := h[args[i]]; !existed {
				added++
			}
			h[args[i]] = args[i+1]
		}
		return fmt.Sprintf(":%d\r\n", added)
	case "hget":
		if len(args) < 3 {
			return "$-1\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		h := s.hashes[key]
		if h == nil {
			return "$-1\r\n"
		}
		val, ok := h[args[2]]
		if !ok {
			return "$-1\r\n"
		}
		return respBulk(val)
	case "hexists":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		if h := s.hashes[key]; h != nil {
			if _, ok := h[args[2]]; ok {
				return ":1\r\n"
			}
		}
		return ":0\r\n"
	case "hmget":
		if len(args) < 3 {
			return "*0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		h := s.hashes[key]
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("*%d\r\n", len(args)-2))
		for _, f := range args[2:] {
			if h == nil {
				sb.WriteString("$-1\r\n")
				continue
			}
			val, ok := h[f]
			if !ok {
				sb.WriteString("$-1\r\n")
				continue
			}
			sb.WriteString(respBulk(val))
		}
		return sb.String()
	case "hdel":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		h := s.hashes[key]
		if h == nil {
			return ":0\r\n"
		}
		deleted := 0
		for _, f := range args[2:] {
			if _, ok := h[f]; ok {
				delete(h, f)
				deleted++
			}
		}
		if len(h) == 0 {
			delete(s.hashes, key)
		}
		return fmt.Sprintf(":%d\r\n", deleted)
	case "hlen":
		if len(args) < 2 {
			return ":0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		return fmt.Sprintf(":%d\r\n", len(s.hashes[key]))
	case "hgetall":
		if len(args) < 2 {
			return "*0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		h := s.hashes[key]
		if len(h) == 0 {
			return "*0\r\n"
		}
		fields := make([]string, 0, len(h))
		for f := range h {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		items := make([]string, 0, len(fields)*2)
		for _, f := range fields {
			items = append(items, f, h[f])
		}
		return respArray(items)
	case "hscan":
		if len(args) < 3 {
			return "*2\r\n$1\r\n0\r\n*0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		cursor, _ := strconv.Atoi(args[2])
		count := 10
		for i := 3; i+1 < len(args); i += 2 {
			if strings.ToUpper(args[i]) == "COUNT" {
				if c, err := strconv.Atoi(args[i+1]); err == nil && c > 0 {
					count = c
				}
			}
		}
		h := s.hashes[key]
		fields := make([]string, 0, len(h))
		for f := range h {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		if cursor >= len(fields) {
			return "*2\r\n$1\r\n0\r\n*0\r\n"
		}
		end := cursor + count
		nextCursor := 0
		if end >= len(fields) {
			end = len(fields)
		} else {
			nextCursor = end
		}
		items := make([]string, 0, (end-cursor)*2)
		for _, f := range fields[cursor:end] {
			items = append(items, f, h[f])
		}
		return "*2\r\n" + respBulk(strconv.Itoa(nextCursor)) + respArray(items)
	case "sadd":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		st := s.sets[key]
		if st == nil {
			st = make(map[string]struct{})
			s.sets[key] = st
		}
		added := 0
		for _, m := range args[2:] {
			if _, ok := st[m]; !ok {
				st[m] = struct{}{}
				added++
			}
		}
		return fmt.Sprintf(":%d\r\n", added)
	case "srem":
		if len(args) < 3 {
			return ":0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		st := s.sets[key]
		if st == nil {
			return ":0\r\n"
		}
		removed := 0
		for _, m := range args[2:] {
			if _, ok := st[m]; ok {
				delete(st, m)
				removed++
			}
		}
		if len(st) == 0 {
			delete(s.sets, key)
		}
		return fmt.Sprintf(":%d\r\n", removed)
	case "smembers":
		if len(args) < 2 {
			return "*0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		st := s.sets[key]
		items := make([]string, 0, len(st))
		for m := range st {
			items = append(items, m)
		}
		sort.Strings(items)
		return respArray(items)
	case "sinter":
		if len(args) < 2 {
			return "*0\r\n"
		}
		s.evictIfExpiredLocked(args[1])
		base := s.sets[args[1]]
		if len(base) == 0 {
			return "*0\r\n"
		}
		var items []string
		for m := range base {
			inAll := true
			for _, k := range args[2:] {
				s.evictIfExpiredLocked(k)
				if _, ok := s.sets[k][m]; !ok {
					inAll = false
					break
				}
			}
			if inAll {
				items = append(items, m)
			}
		}
		sort.Strings(items)
		return respArray(items)
	case "sscan":
		if len(args) < 3 {
			return "*2\r\n$1\r\n0\r\n*0\r\n"
		}
		key := args[1]
		s.evictIfExpiredLocked(key)
		cursor, _ := strconv.Atoi(args[2])
		count := 10
		for i := 3; i+1 < len(args); i += 2 {
			if strings.ToUpper(args[i]) == "COUNT" {
				if c, err := strconv.Atoi(args[i+1]); err == nil && c > 0 {
					count = c
				}
			}
		}
		st := s.sets[key]
		members := make([]string, 0, len(st))
		for m := range st {
			members = append(members, m)
		}
		sort.Strings(members)
		if cursor >= len(members) {
			return "*2\r\n$1\r\n0\r\n*0\r\n"
		}
		end := cursor + count
		nextCursor := 0
		if end >= len(members) {
			end = len(members)
		} else {
			nextCursor = end
		}
		return "*2\r\n" + respBulk(strconv.Itoa(nextCursor)) + respArray(members[cursor:end])
	default:
		return "+OK\r\n"
	}
}

func (s *mockRedisServer) hasExpiry(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.expiry[key]
	return ok && !exp.IsZero()
}

func (s *mockRedisServer) keyPresent(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyExistsLocked(key)
}

func (s *mockRedisServer) setMembers(key string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictIfExpiredLocked(key)
	st := s.sets[key]
	out := make([]string, 0, len(st))
	for m := range st {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}
