package utils

import (
	"context"
	"sync"
	"time"
)

// Router is the contract every vendor template implements: it returns
// the command sequence for each supported diagnostic operation.
type Router interface {
	// Ping returns the command sequence that probes reachability.
	Ping(*RouterConfig, *IPNet) ([]string, error)
	// Traceroute returns the command sequence that records hops to the target.
	Traceroute(*RouterConfig, *IPNet) ([]string, error)
	// BGPSummary returns the command sequence for the BGP neighbour summary.
	BGPSummary(*RouterConfig) ([]string, error)
	// BGPRoute returns the command sequence for a BGP-path lookup by prefix.
	BGPRoute(*RouterConfig, *IPNet) ([]string, error)
	// BGPCommunity returns the command sequence for a standard-community lookup.
	BGPCommunity(*RouterConfig, string) ([]string, error)
	// BGPLargeCommunity returns the command sequence for an RFC 8092 large-community lookup.
	BGPLargeCommunity(*RouterConfig, string) ([]string, error)
	// BGPASPath returns the command sequence for an AS-path regex lookup.
	BGPASPath(*RouterConfig, string) ([]string, error)
	// BGPPeerRoutes returns the command sequence for peer session route lookups.
	BGPPeerRoutes(*RouterConfig, string, string, string) ([]string, error)
}

// NetconfRouter is implemented by a [Router] that can run its commands over
// NETCONF instead of SSH exec.
type NetconfRouter interface {
	// Netconf returns the NETCONF settings, or nil to use SSH exec.
	Netconf() *NetconfSpec
}

// RouterInstance binds a [Router] implementation to its per-device
// [RouterConfig] and a shared [HealthCheck] record.
type RouterInstance struct {
	// Router is the vendor-specific template for this device.
	Router Router
	// Config holds the connection parameters for this device.
	Config *RouterConfig
	// HealthCheck stores the latest reachability state.
	HealthCheck *HealthCheck
}

// HealthCheck records the outcome of the most recent reachability probe.
type HealthCheck struct {
	mu sync.RWMutex
	// Checked is the timestamp of the last completed probe attempt.
	Checked time.Time
	// Healthy reports whether the last probe completed without an SSH error.
	Healthy bool
}

// Snapshot returns a race-free copy of the latest health state and probe timestamp.
func (h *HealthCheck) Snapshot() (healthy bool, checked time.Time) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.Healthy, h.Checked
}

// Set atomically updates the health state and probe timestamp.
func (h *HealthCheck) Set(healthy bool, checked time.Time) {
	h.mu.Lock()
	h.Healthy = healthy
	h.Checked = checked
	h.mu.Unlock()
}

// exec runs cmd over the transport of the router's template: NETCONF when
// the template implements [NetconfRouter] with settings, SSH exec otherwise.
func (rt *RouterInstance) exec(ctx context.Context, cmd []string) ([]string, error) {
	if nr, ok := rt.Router.(NetconfRouter); ok {
		if spec := nr.Netconf(); spec != nil {
			return NetconfExec(ctx, rt.Config, spec, cmd)
		}
	}
	return SSHExec(ctx, rt.Config, cmd)
}

// execStream runs cmd over the transport of the router's template, forwarding
// stdout chunks to onChunk as they arrive.
func (rt *RouterInstance) execStream(ctx context.Context, cmd []string, onChunk func(cmdIndex int, chunk []byte) error) error {
	if nr, ok := rt.Router.(NetconfRouter); ok {
		if spec := nr.Netconf(); spec != nil {
			return NetconfExecStream(ctx, rt.Config, spec, cmd, onChunk)
		}
	}
	return SSHExecStream(ctx, rt.Config, cmd, onChunk)
}

// Healthcheck connects to the router without running a command and updates
// the [HealthCheck] record with the timestamp and outcome. For a NETCONF
// router it also opens and closes a NETCONF session.
func (rt *RouterInstance) Healthcheck(ctx context.Context) error {
	_, err := rt.exec(ctx, []string{})
	rt.HealthCheck.Set(err == nil, time.Now())
	return err
}

// Ping renders and executes the ping command sequence for this router.
func (rt *RouterInstance) Ping(ctx context.Context, param *IPNet) ([]string, error) {
	cmd, err := rt.Router.Ping(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// Traceroute renders and executes the traceroute command sequence.
func (rt *RouterInstance) Traceroute(ctx context.Context, param *IPNet) ([]string, error) {
	cmd, err := rt.Router.Traceroute(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPSummary renders and executes the neighbour-summary command sequence.
func (rt *RouterInstance) BGPSummary(ctx context.Context) ([]string, error) {
	cmd, err := rt.Router.BGPSummary(rt.Config)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPRoute renders and executes the BGP-route lookup command sequence.
func (rt *RouterInstance) BGPRoute(ctx context.Context, param *IPNet) ([]string, error) {
	cmd, err := rt.Router.BGPRoute(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPCommunity renders and executes the standard-community lookup command sequence.
func (rt *RouterInstance) BGPCommunity(ctx context.Context, param string) ([]string, error) {
	cmd, err := rt.Router.BGPCommunity(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPLargeCommunity renders and executes the large-community lookup command sequence.
func (rt *RouterInstance) BGPLargeCommunity(ctx context.Context, param string) ([]string, error) {
	cmd, err := rt.Router.BGPLargeCommunity(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPASPath renders and executes the AS-path regex lookup command sequence.
func (rt *RouterInstance) BGPASPath(ctx context.Context, param string) ([]string, error) {
	cmd, err := rt.Router.BGPASPath(rt.Config, param)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// BGPPeerRoutes renders and executes the peer session route lookup command sequence.
func (rt *RouterInstance) BGPPeerRoutes(ctx context.Context, peerIP, peerName, queryType string) ([]string, error) {
	cmd, err := rt.Router.BGPPeerRoutes(rt.Config, peerIP, peerName, queryType)
	if err != nil {
		return nil, err
	}
	return rt.exec(ctx, cmd)
}

// PingStream renders and streams the ping command sequence for this router.
func (rt *RouterInstance) PingStream(ctx context.Context, param *IPNet, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.Ping(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// TracerouteStream renders and streams the traceroute command sequence.
func (rt *RouterInstance) TracerouteStream(ctx context.Context, param *IPNet, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.Traceroute(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPSummaryStream renders and streams the neighbour-summary command sequence.
func (rt *RouterInstance) BGPSummaryStream(ctx context.Context, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPSummary(rt.Config)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPRouteStream renders and streams the BGP-route lookup command sequence.
func (rt *RouterInstance) BGPRouteStream(ctx context.Context, param *IPNet, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPRoute(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPCommunityStream renders and streams the standard-community lookup command sequence.
func (rt *RouterInstance) BGPCommunityStream(ctx context.Context, param string, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPCommunity(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPLargeCommunityStream renders and streams the large-community lookup command sequence.
func (rt *RouterInstance) BGPLargeCommunityStream(ctx context.Context, param string, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPLargeCommunity(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPASPathStream renders and streams the AS-path regex lookup command sequence.
func (rt *RouterInstance) BGPASPathStream(ctx context.Context, param string, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPASPath(rt.Config, param)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// BGPPeerRoutesStream renders and streams the peer session route lookup command sequence.
func (rt *RouterInstance) BGPPeerRoutesStream(ctx context.Context, peerIP, peerName, queryType string, onChunk func(cmdIndex int, chunk []byte) error) error {
	cmd, err := rt.Router.BGPPeerRoutes(rt.Config, peerIP, peerName, queryType)
	if err != nil {
		return err
	}
	return rt.execStream(ctx, cmd, onChunk)
}

// RouterMap is the in-memory catalogue of every configured router.
type RouterMap []*RouterInstance

// Get returns the first router whose configured name matches name exactly.
func (rm RouterMap) Get(name string) (*RouterInstance, bool) {
	for _, v := range rm {
		if v.Config.Name == name {
			return v, true
		}
	}
	return nil, false
}

// GetByID returns the router whose 1-based public identifier is id.
func (rm RouterMap) GetByID(id int64) (*RouterInstance, bool) {
	id = id - 1
	if id < 0 || id >= int64(len(rm)) {
		return nil, false
	}
	return rm[id], true
}
