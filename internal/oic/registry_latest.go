package oic

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
)

type releaseVersion [3]uint64

func numericRelease(s string) (releaseVersion, bool) {
	var version releaseVersion
	parts := strings.Split(s, ".")
	if len(parts) != len(version) {
		return version, false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || len(part) > 1 && part[0] == '0' {
			return version, false
		}
		version[i] = n
	}
	return version, true
}

// Scan all search pages: resolve_package alone may truncate its candidates.
// Pin the winning publisher, kind, version and digest before resolving a URL.
func (h *Host) latestRelease(ctx context.Context, selected registrySource, args map[string]any) (map[string]any, error) {
	query := map[string]any{"keyword": args["name"], "platform": args["platform"], "arch": args["arch"], "limit": 100}
	var best map[string]any
	var highest releaseVersion
	seen := make(map[releaseVersion]bool)
	cursors := make(map[string]bool)
	for page := 0; page < 100; page++ {
		result, err := h.registryCall(ctx, selected, "search_packages", query)
		if err != nil {
			return nil, err
		}
		items, ok := result["items"].([]any)
		if !ok {
			return nil, errors.New("invalid Registry search response")
		}
		for _, item := range items {
			r, ok := item.(map[string]any)
			if !ok {
				return nil, errors.New("invalid Registry search result")
			}
			if r["name"] != args["name"] || r["platform"] != args["platform"] || r["arch"] != args["arch"] ||
				r["deprecated"] == true || args["kind"] != nil && r["kind"] != args["kind"] ||
				args["publisher"] != nil && r["publisher"] != args["publisher"] {
				continue
			}
			version, numeric := numericRelease(str(r, "version"))
			if !numeric {
				continue
			}
			if str(r, "publisher") == "" || r["kind"] != "app" && r["kind"] != "bundle" || !validDigest(str(r, "sha256")) ||
				r["deprecated"] != nil && r["deprecated"] != false {
				return nil, errors.New("incomplete Registry version metadata")
			}
			if best != nil && (r["publisher"] != best["publisher"] || r["kind"] != best["kind"]) {
				return nil, errors.New("ambiguous latest release, specify registry/app|bundle/publisher/name")
			}
			if seen[version] {
				return nil, errors.New("ambiguous Registry version")
			}
			seen[version] = true
			if best == nil || slices.Compare(version[:], highest[:]) > 0 {
				best, highest = r, version
			}
		}
		next, ok := result["next_cursor"].(string)
		if result["next_cursor"] != nil && !ok || cursors[next] {
			return nil, errors.New("invalid Registry search cursor")
		}
		if next == "" {
			if best == nil {
				return nil, errors.New("no non-deprecated x.y.z release for this platform")
			}
			return best, nil
		}
		query["cursor"], cursors[next] = next, true
	}
	return nil, errors.New("Registry search exceeded page limit, specify an exact version")
}
