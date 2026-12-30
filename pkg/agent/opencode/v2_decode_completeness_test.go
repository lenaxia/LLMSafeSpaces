package opencode

// Design 0081 §3B field-loss audit: the V2 store wire is decoded into
// structs that model only some keys — and a dropped key is how an
// aborted step became "generation produced no content" (V2Message had
// no error field). This test decodes the live 2.5.1 key-shape capture
// and fails on any key the structs neither model nor list below as a
// DOCUMENTED drop, so the next drop is a red test, not an incident.

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// v2DocumentedDrops: key path → why it is intentionally not modeled.
var v2DocumentedDrops = map[string]string{
	"message.rawFinish":     "the provider's raw finish string; finish (normalized) is modeled",
	"message.metadata":      "harness bookkeeping on user/system/synthetic/compaction records; no contract surface",
	"message.description":   "system/synthetic record caption; the record text is modeled",
	"message.model.variant": "model variant tag; the contract ModelRef has no variant",
	"part.native":           "provider-native reasoning signature; opaque, never rendered",
	"part.executed":         "harness execution flag; the tool status is modeled",
	"part.state.metadata":   "tool bookkeeping (shell ids, truncation); output and error are modeled",
}

func jsonKeys(t reflect.Type) map[string]reflect.Type {
	for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	out := map[string]reflect.Type{}
	if t.Kind() != reflect.Struct {
		return out
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "-" || tag == "" {
			continue
		}
		out[tag] = f.Type
	}
	return out
}

// unmodeled walks raw against the struct type and returns every key path
// the type does not model. json.RawMessage fields accept anything.
func unmodeled(prefix string, raw any, t reflect.Type, out map[string]bool) {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t == reflect.TypeOf(json.RawMessage{}) {
		return
	}
	switch v := raw.(type) {
	case []any:
		if t.Kind() == reflect.Slice {
			for _, e := range v {
				unmodeled(prefix, e, t.Elem(), out)
			}
		}
	case map[string]any:
		if t.Kind() != reflect.Struct {
			return
		}
		keys := jsonKeys(t)
		for k, sub := range v {
			ft, ok := keys[k]
			if !ok {
				out[prefix+k] = true
				continue
			}
			unmodeled(prefix+k+".", sub, ft, out)
		}
	}
}

func TestV2StoreWire_EveryKeyModeledOrDocumentedDrop(t *testing.T) {
	raw, err := os.ReadFile("testdata/v2_store_keyset_2_5_1.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, m := range env.Data {
		// Parts are walked against V2ContentPart (its custom
		// UnmarshalJSON keeps a Raw copy, which is not a model).
		content, _ := m["content"].([]any)
		delete(m, "content")
		unmodeled("message.", m, reflect.TypeOf(V2Message{}), found)
		for _, p := range content {
			unmodeled("part.", p, reflect.TypeOf(V2ContentPart{}), found)
		}
	}
	var undocumented []string
	for k := range found {
		if _, ok := v2DocumentedDrops[k]; !ok {
			undocumented = append(undocumented, k)
		}
	}
	sort.Strings(undocumented)
	if len(undocumented) > 0 {
		t.Fatalf("V2 store keys neither modeled nor documented as drops: %v — model them (the outcome must ride) or add each to v2DocumentedDrops with its reason", undocumented)
	}
}

func TestTranslateV2Tool_ErrorRecordRides(t *testing.T) {
	var cp V2ContentPart
	if err := json.Unmarshal([]byte(`{"type":"tool","id":"tu2","name":"shell","state":{"status":"error","input":{},"error":{"type":"aborted","message":"Tool execution interrupted"}}}`), &cp); err != nil {
		t.Fatal(err)
	}
	tp := translateV2Tool(cp)
	if tp == nil || tp.State.Error != "Tool execution interrupted" {
		t.Fatalf("tool error record dropped: %+v", tp)
	}
}
