package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expandEnv substitutes ${VAR} and ${VAR:-default}. A variable without a
// default that is not set is an error.
func expandEnv(data []byte, lookup func(string) (string, bool)) ([]byte, error) {
	var missing string
	out := envRe.ReplaceAllFunc(data, func(m []byte) []byte {
		sub := envRe.FindSubmatch(m)
		name := string(sub[1])
		hasDefault := strings.Contains(string(m), ":-")
		if v, ok := lookup(name); ok {
			return []byte(v)
		}
		if hasDefault {
			return sub[2]
		}
		if missing == "" {
			missing = name
		}
		return m
	})
	if missing != "" {
		return nil, fmt.Errorf("environment variable %s is not set", missing)
	}
	return out, nil
}

func cloneAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[k] = cloneAny(val)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, val := range t {
			s[i] = cloneAny(val)
		}
		return s
	default:
		return v
	}
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return cloneAny(m).(map[string]any)
}

// mergeMaps deep-merges src into dst. Maps merge recursively; scalars and
// slices from src replace dst values.
func mergeMaps(dst, src map[string]any) {
	for k, sv := range src {
		if sm, ok := sv.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeMaps(dm, sm)
				continue
			}
			dst[k] = cloneAny(sm)
			continue
		}
		dst[k] = cloneAny(sv)
	}
}

// walkLeaves reports every leaf (scalar or slice) with its dotted path.
func walkLeaves(node any, prefix string, fn func(path string, val any)) {
	switch t := node.(type) {
	case map[string]any:
		for k, v := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			walkLeaves(v, p, fn)
		}
	case []any:
		// A slice of maps (e.g. channels) is traversed with numeric segments;
		// a slice of scalars is a leaf value.
		hasMap := false
		for _, e := range t {
			if _, ok := e.(map[string]any); ok {
				hasMap = true
				break
			}
		}
		if !hasMap {
			fn(prefix, t)
			return
		}
		for i, e := range t {
			p := strconv.Itoa(i)
			if prefix != "" {
				p = prefix + "." + p
			}
			walkLeaves(e, p, fn)
		}
	default:
		fn(prefix, node)
	}
}

func getPath(m map[string]any, path string) (any, bool) {
	segs := strings.Split(path, ".")
	var node any = m
	for _, seg := range segs {
		if idx, err := strconv.Atoi(seg); err == nil {
			arr, ok := node.([]any)
			if !ok || idx < 0 || idx >= len(arr) {
				return nil, false
			}
			node = arr[idx]
			continue
		}
		mm, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		node, ok = mm[seg]
		if !ok {
			return nil, false
		}
	}
	return node, true
}

// setPath sets a value at a dotted path. Numeric segments index into slices;
// map segments create intermediate maps when missing.
func setPath(root map[string]any, path string, val any) error {
	segs := strings.Split(path, ".")
	_, err := setPathNode(root, segs, val)
	return err
}

func setPathNode(node any, segs []string, val any) (any, error) {
	if len(segs) == 0 {
		return val, nil
	}
	seg := segs[0]
	if idx, err := strconv.Atoi(seg); err == nil {
		arr, ok := node.([]any)
		if !ok {
			return nil, fmt.Errorf("path segment %q expects a list", seg)
		}
		if idx < 0 || idx >= len(arr) {
			return nil, fmt.Errorf("index %d out of range (len %d)", idx, len(arr))
		}
		nv, err := setPathNode(arr[idx], segs[1:], val)
		if err != nil {
			return nil, err
		}
		arr[idx] = nv
		return arr, nil
	}
	m, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("path segment %q expects a mapping", seg)
	}
	child, exists := m[seg]
	if !exists {
		if len(segs) == 1 {
			m[seg] = val
			return m, nil
		}
		if _, err := strconv.Atoi(segs[1]); err == nil {
			return nil, fmt.Errorf("cannot index missing path %q", strings.Join(segs, "."))
		}
		nv, err := setPathNode(map[string]any{}, segs[1:], val)
		if err != nil {
			return nil, err
		}
		m[seg] = nv
		return m, nil
	}
	nv, err := setPathNode(child, segs[1:], val)
	if err != nil {
		return nil, err
	}
	m[seg] = nv
	return m, nil
}
