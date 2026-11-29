package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// volatileRawKeys are transport fields a source rewrites on every read of an
// unchanged conversation (pagination/cache metadata, read markers). They carry
// no archived information, so they are ignored when deciding whether a raw
// response is new. The response itself is always stored verbatim.
var volatileRawKeys = map[string]bool{
	"response_metadata": true,
	"cache_ts":          true,
	"latest_reply":      true,
}

// rawInformation renders the information a verbatim transport response carries:
// canonical JSON without volatile transport fields, without regenerated
// rich-text block ids and with user-id sets sorted. A body that is not JSON is
// compared byte for byte.
func rawInformation(b []byte) string {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || d.More() {
		return "bytes:" + string(b)
	}
	c, e := Canonical(stripVolatile(v))
	if e != nil {
		return "bytes:" + string(b)
	}
	return "json:" + string(c)
}

func stripVolatile(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k := range volatileRawKeys {
			delete(t, k)
		}
		if t["type"] == "rich_text" {
			delete(t, "block_id")
		}
		for k, c := range t {
			t[k] = stripVolatile(c)
			if us, ok := t[k].([]any); ok && k == "users" && scalars(us) {
				sort.Slice(us, func(i, j int) bool { return fmt.Sprint(us[i]) < fmt.Sprint(us[j]) })
			}
		}
	case []any:
		for i, c := range t {
			t[i] = stripVolatile(c)
		}
	}
	return v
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
			known[rawInformation(b)] = true
		} else {
			fresh = append(fresh, p)
		}
	}
	sort.Strings(fresh)
	added := 0
	for _, p := range fresh {
		info := rawInformation(v.RawDocuments[p])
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
