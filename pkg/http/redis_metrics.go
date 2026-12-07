package http

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/redis/go-redis/v9"
)

// redisMetricsHook records Redis client command counts and latencies
// into a Prometheus [metrics.Registry].
type redisMetricsHook struct {
	reg *metrics.Registry
}

// newRedisMetricsHook returns a [redis.Hook] that records command metrics
// into reg.
func newRedisMetricsHook(reg *metrics.Registry) redis.Hook {
	return &redisMetricsHook{reg: reg}
}

// DialHook passes through dial calls without additional instrumentation.
func (h *redisMetricsHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

// ProcessHook times individual Redis commands and records normalized
// command name and result into the registry.
func (h *redisMetricsHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmd)
		h.reg.RecordRedisCommand(
			metrics.NormalizeRedisCommand(cmd.Name()),
			redisCommandResult(err),
			time.Since(start),
		)
		return err
	}
}

// ProcessPipelineHook times Redis pipeline batches and records them under
// the normalized "pipeline" command label.
func (h *redisMetricsHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmds)
		h.reg.RecordRedisCommand("pipeline", redisCommandResult(err), time.Since(start))
		return err
	}
}

// redisCommandResult maps a Redis command error to its low-cardinality
// result label.
func redisCommandResult(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, redis.Nil):
		return "nil"
	default:
		return "error"
	}
}

// redisPoolStatsFunc returns a closure that reads pool counters from rdb
// for scrape-time emission by [metrics.RegisterRedisPoolCollector].
func redisPoolStatsFunc(rdb *redis.Client) func() metrics.RedisPoolSnapshot {
	return func() metrics.RedisPoolSnapshot {
		if rdb == nil {
			return metrics.RedisPoolSnapshot{}
		}
		ps := rdb.PoolStats()
		if ps == nil {
			return metrics.RedisPoolSnapshot{}
		}
		return metrics.RedisPoolSnapshot{
			Hits:       ps.Hits,
			Misses:     ps.Misses,
			Timeouts:   ps.Timeouts,
			TotalConns: ps.TotalConns,
			IdleConns:  ps.IdleConns,
			StaleConns: ps.StaleConns,
		}
	}
}
