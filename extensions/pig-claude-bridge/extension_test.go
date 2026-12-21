package claudebridge

import (
	"reflect"
	"regexp"
	"testing"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/bridge"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/config"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/models"
)

func TestExtensionFactoryReturnsNamedExtension(t *testing.T) {
	a, b := Extension(), Extension()
	if a == nil || b == nil {
		t.Fatal("Extension() returned nil")
	}
	if a == b {
		t.Fatal("Extension() returned the same value twice")
	}
	// PiG refuses an extension whose name differs from its directory (name_mismatch).
	if a.Name() != "pig-claude-bridge" {
		t.Fatalf("name = %q", a.Name())
	}
}

var _ bridge.Host = (*sdkHost)(nil)

func TestRegisteredModelsComeFromCatalog(t *testing.T) {
	plan := "max"
	list := providerModels(&config.ProviderConfig{Plan: &plan})
	if len(list) == 0 {
		t.Fatal("no models")
	}
	dated := regexp.MustCompile(`-\d{8}$`)
	for _, m := range list {
		if m["provider"] != "claude-bridge" {
			t.Errorf("%v: provider = %v", m["id"], m["provider"])
		}
		if dated.MatchString(m["id"].(string)) {
			t.Errorf("dated alias %v", m["id"])
		}
	}
	want := models.ApplyLongContext(models.BuildModels(models.Catalog()), models.LongContextSettings{Plan: "max"})
	if !reflect.DeepEqual(list, want) {
		t.Error("models do not reflect ApplyLongContext for plan max")
	}
}

func TestCompactTagRendersMissingValuesAsTheTypeScriptDoes(t *testing.T) {
	for _, c := range []struct {
		data map[string]any
		want string
	}{
		{map[string]any{"reason": "threshold", "willRetry": false}, "session_compact:threshold:willRetry=false"},
		{map[string]any{}, "session_compact:undefined:willRetry=undefined"},
		{map[string]any{"reason": nil, "willRetry": true}, "session_compact:null:willRetry=true"},
	} {
		if got := compactTag(c.data); got != c.want {
			t.Errorf("compactTag(%v) = %q, want %q", c.data, got, c.want)
		}
	}
}
