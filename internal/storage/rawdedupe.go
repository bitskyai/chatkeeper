package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// rawInformation canonicalizes JSON using only the source-provided rules.
// Invalid JSON is compared byte for byte.
func rawInformation(b []byte, rules pluginapi.RawNormalization) string {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return "bytes:" + string(b)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return "bytes:" + string(b)
	}
	for _, rule := range rules.Ignore {
		applyPath(v, rule.Path, func(parent map[string]any, key string) {
			if rule.MatchKey == "" || parent[rule.MatchKey] == rule.MatchValue {
				delete(parent, key)
			}
		})
	}
	for _, path := range rules.Unordered {
		applyPath(v, path, func(parent map[string]any, key string) {
			if values, ok := parent[key].([]any); ok && scalars(values) {
				sort.Slice(values, func(i, j int) bool { return fmt.Sprint(values[i]) < fmt.Sprint(values[j]) })
			}
		})
	}
	c, e := Canonical(v)
	if e != nil {
		return "bytes:" + string(b)
	}
	return "json:" + string(c)
}

func applyPath(v any, path []string, apply func(map[string]any, string)) {
	if len(path) == 0 {
		return
	}
	if path[0] == "*" {
		if values, ok := v.([]any); ok {
			for _, value := range values {
				applyPath(value, path[1:], apply)
			}
		}
		return
	}
	if object, ok := v.(map[string]any); ok {
		if len(path) == 1 {
			apply(object, path[0])
		} else {
			applyPath(object[path[0]], path[1:], apply)
		}
	}
}

func scalars(vs []any) bool {
	for _, v := range vs {
		switch v.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return true
}

// dropRepeatedRaw removes raw responses the merge added that repeat the
// information of a response already in the union (a re-read of an unchanged
// conversation). It returns how many new raw responses carry new information;
// those stay in the union and make the save a change.
func dropRepeatedRaw(old, v *pluginapi.Snapshot) int {
	known := map[string]bool{}
	fresh := []string{}
	for p, b := range v.RawDocuments {
		if _, had := old.Documents[p]; had {
			known[rawInformation(b, v.RawNormalization)] = true
		} else {
			fresh = append(fresh, p)
		}
	}
	sort.Strings(fresh)
	added := 0
	for _, p := range fresh {
		info := rawInformation(v.RawDocuments[p], v.RawNormalization)
		if known[info] {
			delete(v.RawDocuments, p)
			if strings.HasPrefix(p, "raw/") {
				delete(v.Documents, p)
			}
			continue
		}
		known[info] = true
		added++
	}
	return added
}
