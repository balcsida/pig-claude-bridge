package bridge

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestPartialToolArgs(t *testing.T) {
	for text, want := range map[string]string{
		``:                                `null`,
		`{`:                               `{}`,
		`{"pa`:                            `{}`,
		`{"path"`:                         `{}`,
		`{"path":`:                        `{}`,
		`{"path":"/tmp/fo`:                `{"path":"/tmp/fo"}`,
		`{"path":"/tmp/foo","con`:         `{"path":"/tmp/foo"}`,
		`{"path":"a\`:                     `{"path":"a"}`,
		`{"path":"a\n\u00`:                `{"path":"a\n"}`,
		`{"path":"a \"q\" b`:              `{"path":"a \"q\" b"}`,
		`{"n":12`:                         `{"n":12}`,
		`{"n":-`:                          `{}`,
		`{"n":1.`:                         `{}`,
		`{"n":1.5e`:                       `{"n":1.5}`,
		`{"a":1,"ok":tr`:                  `{"a":1,"ok":true}`,
		`{"a":1,"v":nu`:                   `{"a":1,"v":null}`,
		`{"a":1,`:                         `{"a":1}`,
		`{"edits":[{"old":"x","new":"y`:   `{"edits":[{"old":"x","new":"y"}]}`,
		`{"edits":[{"old":"x"},`:          `{"edits":[{"old":"x"}]}`,
		`{"list":[1,2`:                    `{"list":[1,2]}`,
		`{"a":{"b":{}},"c":"d"} trailing`: `{"a":{"b":{}},"c":"d"}`,
		`[1,2`:                            `null`, // tool arguments are an object
		`"text`:                           `null`,
		`{"a":bogus`:                      `{}`, // an unknown word is dropped
	} {
		var wantArgs map[string]any
		if err := json.Unmarshal([]byte(want), &wantArgs); err != nil {
			t.Fatal(err)
		}
		if got := partialToolArgs(text); !reflect.DeepEqual(got, wantArgs) {
			t.Errorf("partialToolArgs(%q) = %v, want %s", text, got, want)
		}
	}
	// Every prefix of a document parses without panicking, and the whole of it parses to itself.
	const doc = `{"path":"/tmp/é\u00e9\\n","edits":[{"oldText":"a\"b","newText":""},{"n":-1.5e+3,"ok":false,"v":null}],"deep":{"x":[[],{}]}}`
	var whole map[string]any
	if err := json.Unmarshal([]byte(doc), &whole); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= len(doc); i++ {
		got := partialToolArgs(doc[:i])
		if i > 0 && got == nil {
			t.Errorf("prefix %q parsed to nothing", doc[:i])
		}
	}
	if got := partialToolArgs(doc); !reflect.DeepEqual(got, whole) {
		t.Errorf("whole document = %v", got)
	}
}
