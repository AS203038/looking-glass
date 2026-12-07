package metrics

import "testing"

var allowedHTTPRoutes = map[string]struct{}{
	"rpc":                 {},
	"grpc_health":         {},
	"env_js":              {},
	"manifest":            {},
	"security_txt":        {},
	"communities_publish": {},
	"webui_asset":         {},
	"other":               {},
}

var allowedHTTPMethods = map[string]struct{}{
	"GET":     {},
	"POST":    {},
	"HEAD":    {},
	"OPTIONS": {},
	"OTHER":   {},
}

var allowedRedisCommands = map[string]struct{}{
	"get": {}, "set": {}, "setnx": {}, "del": {}, "expire": {}, "exists": {},
	"hget": {}, "hset": {}, "hdel": {}, "hmget": {}, "hscan": {}, "hgetall": {},
	"sadd": {}, "srem": {}, "sscan": {}, "smembers": {},
	"pipeline": {}, "hello": {}, "client": {}, "ping": {}, "other": {},
}

// FuzzNormalizeHTTPRoute verifies that NormalizeHTTPRoute maps arbitrary URL paths into its fixed low-cardinality allowlist without panicking.
func FuzzNormalizeHTTPRoute(f *testing.F) {
	seeds := []string{
		"/",
		"/_app/env.js",
		"/_app/immutable/chunks/main.js",
		"/site.webmanifest",
		"/.well-known/security.txt",
		"/.well-known/bgp-communities.json",
		"/lookingglass.v0.LookingGlassService/Ping",
		"/grpc.health.v1.Health/Check",
		"/favicon.ico",
		"/unknown/192.0.2.1/traceroute",
		"",
		"//evil",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		got := NormalizeHTTPRoute(p)
		if _, ok := allowedHTTPRoutes[got]; !ok {
			t.Fatalf("NormalizeHTTPRoute(%q) = %q, outside allowlist", p, got)
		}
	})
}

// FuzzNormalizeHTTPMethod verifies that NormalizeHTTPMethod always produces a bounded method label.
func FuzzNormalizeHTTPMethod(f *testing.F) {
	for _, s := range []string{"GET", "get", "POST", "HEAD", "OPTIONS", "DELETE", "TRACE", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, m string) {
		got := NormalizeHTTPMethod(m)
		if _, ok := allowedHTTPMethods[got]; !ok {
			t.Fatalf("NormalizeHTTPMethod(%q) = %q, outside allowlist", m, got)
		}
	})
}

// FuzzNormalizeRedisCommand verifies that NormalizeRedisCommand always produces a bounded lowercase verb label.
func FuzzNormalizeRedisCommand(f *testing.F) {
	for _, s := range []string{"get", "SET", "hscan", "pipeline", "KEYS", "FLUSHALL", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		got := NormalizeRedisCommand(cmd)
		if _, ok := allowedRedisCommands[got]; !ok {
			t.Fatalf("NormalizeRedisCommand(%q) = %q, outside allowlist", cmd, got)
		}
	})
}
