package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/spf13/cobra"
	yaml "gopkg.in/yaml.v2"
)

// loadCachedIndex reads the locally cached public index without hitting the network.
func loadCachedIndex() *LookingGlassIndex {
	cachePath := filepath.Join(getCacheDir(), "public_index.yaml")
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil
	}
	var idx LookingGlassIndex
	if yaml.Unmarshal(data, &idx) != nil {
		return nil
	}
	return &idx
}

// loadCachedRouters reads the locally cached router list for instanceURL without network I/O.
func loadCachedRouters(instanceURL string) []*pb.Router {
	if instanceURL == "" {
		return nil
	}
	hash := sha256.Sum256([]byte(instanceURL))
	cachePath := filepath.Join(getCacheDir(), fmt.Sprintf("routers_%x.json", hash))
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil
	}
	var routers []*pb.Router
	if json.Unmarshal(data, &routers) != nil {
		return nil
	}
	return routers
}

// resolveCachedInstanceURL resolves an instance name, ASN, or URL using only the local cache.
func resolveCachedInstanceURL(arg string) string {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return ""
	}
	if u, err := url.Parse(arg); err == nil && u.Scheme != "" && u.Host != "" {
		return arg
	}
	idx := loadCachedIndex()
	if idx == nil {
		return ""
	}
	needle := strings.ToLower(arg)
	needleASN := strings.TrimPrefix(needle, "as")
	for _, lg := range idx.LookingGlasses {
		lgName := strings.ToLower(lg.Name)
		lgASN := strings.ToLower(lg.ASN)
		if lgName == needle || lgASN == needle || lgASN == needleASN {
			return lg.URL
		}
	}
	return ""
}

// completeInstances suggests instance names from the local public-index cache.
func completeInstances(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 && toComplete != "" {
		// Only first arg when used as positional arg function; flag completion passes empty args.
	}
	idx := loadCachedIndex()
	if idx == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	needle := strings.ToLower(toComplete)
	out := make([]string, 0, len(idx.LookingGlasses))
	for _, lg := range idx.LookingGlasses {
		if needle == "" ||
			strings.Contains(strings.ToLower(lg.Name), needle) ||
			strings.Contains(strings.ToLower(lg.ASN), needle) {
			out = append(out, fmt.Sprintf("%s\tAS%s · %s", lg.Name, strings.TrimPrefix(strings.ToUpper(lg.ASN), "AS"), lg.URL))
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeRouters suggests cached router names (plus "all") for instanceArg.
func completeRouters(instanceArg, toComplete string) ([]string, cobra.ShellCompDirective) {
	// Support comma-separated router lists by completing only the trailing segment.
	prefix := ""
	segment := toComplete
	if idx := strings.LastIndex(toComplete, ","); idx >= 0 {
		prefix = toComplete[:idx+1]
		segment = toComplete[idx+1:]
	}
	needle := strings.ToLower(segment)

	var out []string
	if prefix == "" && (needle == "" || strings.HasPrefix("all", needle)) {
		out = append(out, "all\tall healthy routers")
	}

	u := resolveCachedInstanceURL(instanceArg)
	for _, rt := range loadCachedRouters(u) {
		name := rt.GetName()
		if needle != "" && !strings.Contains(strings.ToLower(name), needle) {
			continue
		}
		health := "unhealthy"
		if rt.GetHealth().GetHealthy() {
			health = "healthy"
		}
		desc := health
		if loc := rt.GetLocation(); loc != "" {
			desc = fmt.Sprintf("%s (%s)", loc, health)
		}
		out = append(out, fmt.Sprintf("%s%s\t%s", prefix, name, desc))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeInstanceOnly completes a single optional <instance> positional argument.
func completeInstanceOnly(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if strings.TrimSpace(opts.Instance) != "" || len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return completeInstances(nil, args, toComplete)
}

// completeInstanceAndRouter returns a Cobra ValidArgsFunction that completes
// <instance> at position 0 (unless -i/--instance / LG_INSTANCE is set) and
// <router> at the corresponding router position.
func completeInstanceAndRouter(hasTarget bool) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		instanceFlagSet := strings.TrimSpace(opts.Instance) != "" || cmd.Flags().Changed("instance")
		if instanceFlagSet {
			if len(args) == 0 {
				return completeRouters(opts.Instance, toComplete)
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		switch len(args) {
		case 0:
			return completeInstances(cmd, args, toComplete)
		case 1:
			return completeRouters(args[0], toComplete)
		default:
			_ = hasTarget
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
	}
}
