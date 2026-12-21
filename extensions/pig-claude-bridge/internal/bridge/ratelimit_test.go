package bridge

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func fp(f float64) *float64 { return &f }

func windows() map[string]*UsageWindow {
	return map[string]*UsageWindow{
		"five_hour":                  {Utilization: fp(0.14), ResetsAt: fp(1789770600)},
		"seven_day":                  {Utilization: fp(0.01), ResetsAt: fp(1790042400)},
		"seven_day_overage_included": {Utilization: fp(0.5), ResetsAt: fp(1790042400)},
	}
}

func TestRateLimitHeaders(t *testing.T) {
	const prefix = "anthropic-ratelimit-unified-"
	t.Run("reports the event's own window when there are no unifiedWindows (pi-claude-bridge #275)", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{Status: "allowed_warning", ResetsAt: fp(1789770600), RateLimitType: "five_hour", Utilization: fp(0.92)})
		if got[prefix+"5h-utilization"] != "0.92" || got[prefix+"5h-reset"] != "1789770600" {
			t.Fatalf("headers = %v", got)
		}
	})
	t.Run("prefers unifiedWindows over the event's own window", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{Status: "allowed", ResetsAt: fp(1789000000), RateLimitType: "five_hour", Utilization: fp(0.9),
			UnifiedWindows: map[string]*UsageWindow{"five_hour": {Utilization: fp(0.14), ResetsAt: fp(1789770600)}}})
		if got[prefix+"5h-utilization"] != "0.14" || got[prefix+"5h-reset"] != "1789770600" {
			t.Fatalf("headers = %v", got)
		}
	})
	t.Run("reports an overage window, keeping the explicit overage reset", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{Status: "allowed_warning", ResetsAt: fp(1789000000), RateLimitType: "overage", Utilization: fp(0.8), OverageResetsAt: fp(1790812800)})
		if got[prefix+"overage-utilization"] != "0.8" || got[prefix+"overage-reset"] != "1790812800" {
			t.Fatalf("headers = %v", got)
		}
	})
	t.Run("does not invent a window header for a claim the API has no window for", func(t *testing.T) {
		for name := range rateLimitHeaders(RateLimitInfo{Status: "allowed_warning", RateLimitType: "seven_day_opus", Utilization: fp(0.5)}) {
			if strings.HasSuffix(name, "-utilization") {
				t.Fatalf("invented %s", name)
			}
		}
	})
	t.Run("names each unified window with Claude Code's header abbreviation", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{
			Status: "allowed", ResetsAt: fp(1789770600), RateLimitType: "five_hour", UnifiedWindows: windows(),
		})
		want := map[string]string{
			"anthropic-ratelimit-unified-status":               "allowed",
			"anthropic-ratelimit-unified-reset":                "1789770600",
			"anthropic-ratelimit-unified-representative-claim": "five_hour",
			"anthropic-ratelimit-unified-5h-utilization":       "0.14",
			"anthropic-ratelimit-unified-5h-reset":             "1789770600",
			"anthropic-ratelimit-unified-7d-utilization":       "0.01",
			"anthropic-ratelimit-unified-7d-reset":             "1790042400",
			"anthropic-ratelimit-unified-7d_oi-utilization":    "0.5",
			"anthropic-ratelimit-unified-7d_oi-reset":          "1790042400",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("headers = %v", got)
		}
	})
	t.Run("keeps a window name Claude Code has no abbreviation for", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{Status: "allowed", UnifiedWindows: map[string]*UsageWindow{"seven_day_opus": {Utilization: fp(0.3)}}})
		if got["anthropic-ratelimit-unified-seven_day_opus-utilization"] != "0.3" {
			t.Fatalf("headers = %v", got)
		}
	})
	t.Run("reports a rejection in the headers", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{Status: "rejected", RateLimitType: "five_hour", OverageStatus: "rejected", OverageResetsAt: fp(1790812800)})
		for name, want := range map[string]string{
			"anthropic-ratelimit-unified-status":         "rejected",
			"anthropic-ratelimit-unified-overage-status": "rejected",
			"anthropic-ratelimit-unified-overage-reset":  "1790812800",
		} {
			if got[name] != want {
				t.Fatalf("%s = %q, want %q", name, got[name], want)
			}
		}
	})
	t.Run("sets nothing for absent fields and absent windows", func(t *testing.T) {
		got := rateLimitHeaders(RateLimitInfo{UnifiedWindows: map[string]*UsageWindow{"five_hour": nil}})
		if len(got) != 0 {
			t.Fatalf("headers = %v", got)
		}
	})
}

func TestResultErrorText(t *testing.T) {
	errorResult := map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "Prompt is too long"}
	cases := []struct {
		name  string
		frame map[string]any
		want  string
		ok    bool
	}{
		{"treats is_error on a success-shaped result as a failure", errorResult, "Prompt is too long", true},
		{"returns not-ok for a genuine success", map[string]any{"subtype": "success", "is_error": false, "result": "a summary"}, "", false},
		{"joins errors[] for the dedicated error subtypes", map[string]any{"subtype": "error_during_execution", "errors": []any{"boom", "bang"}}, "boom\nbang", true},
		{"names an empty is_error result", map[string]any{"subtype": "success", "is_error": true, "result": ""}, "Claude Code reported an error", true},
		{"names a subtype with no detail", map[string]any{"subtype": "error_max_budget_usd"}, "Claude Code failed: error_max_budget_usd", true},
		{"names an empty errors[]", map[string]any{"subtype": "error_during_execution", "errors": []any{}}, "Claude Code failed: error_during_execution", true},
		{"uses a string error field", map[string]any{"subtype": "error_during_execution", "error": "bad"}, "bad", true},
		{"names a result with no subtype", map[string]any{}, "Claude Code failed: unknown result", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := resultErrorText(c.frame)
			if got != c.want || ok != c.ok {
				t.Fatalf("got (%q, %v), want (%q, %v)", got, ok, c.want, c.ok)
			}
		})
	}
}

func useUTC(t *testing.T) {
	t.Helper()
	saved := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = saved })
}

func TestDescribeRateLimitFailure(t *testing.T) {
	useUTC(t)
	const limitText = "You're out of extra usage · resets 6:30pm (America/New_York)"
	t.Run("is named as a rate limit so fallback chains fire", func(t *testing.T) {
		got := describeRateLimitFailure(rateLimitRejection{RateLimitType: "five_hour", ResetsAt: fp(1786141800)}, limitText)
		want := "Claude quota exceeded — rate limit (five_hour) — resets 10:30:00 PM: " + limitText
		if got != want {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("omits the type and reset time the rejection lacks", func(t *testing.T) {
		got := describeRateLimitFailure(rateLimitRejection{}, "x")
		if got != "Claude quota exceeded — rate limit: x" {
			t.Fatalf("got %q", got)
		}
	})
}

// Not ported from tests/unit-rate-limit.mjs, because they test the onResponse hand-off PiG
// lacks (D1): "hands every recorded event to the provider call's onResponse" and "finishes the
// turn when onResponse throws". "reports each event before the next event of the call that
// owns the stream" is TestRateLimitEventsAreReportedOnTheCallThatOwnsTheStream
// (provider_test.go), and "drops an aborted query's held event instead of reporting it on the
// next query" holds by construction: the held event lives on the aborted query's own
// QueryContext, which no later query reads.

func rateLimitQuery() *QueryContext {
	q := newQueryContext()
	q.currentPiStream = &sdk.ModelEventStream{}
	return q
}

func TestReportHeldRateLimit(t *testing.T) {
	t.Run("writes the held headers to the debug log and clears the event", func(t *testing.T) {
		b, _, agentDir := newTestBridge(t, true)
		q := rateLimitQuery()
		q.heldRateLimit = &RateLimitInfo{Status: "allowed", RateLimitType: "five_hour", UnifiedWindows: map[string]*UsageWindow{"five_hour": {Utilization: fp(0.1), ResetsAt: fp(1789770600)}}}
		b.reportHeldRateLimit(q)
		want := `rate limit: headers {"anthropic-ratelimit-unified-5h-reset":"1789770600","anthropic-ratelimit-unified-5h-utilization":"0.1","anthropic-ratelimit-unified-representative-claim":"five_hour","anthropic-ratelimit-unified-status":"allowed"}`
		if log := readDebugLog(t, agentDir); !strings.Contains(log, want) {
			t.Fatalf("log = %s", log)
		}
		if q.heldRateLimit != nil {
			t.Fatal("held event not cleared")
		}
	})
	t.Run("a call whose stream has ended hears nothing and keeps the event held", func(t *testing.T) {
		b, _, _ := newTestBridge(t, true)
		q := newQueryContext()
		q.heldRateLimit = &RateLimitInfo{Status: "allowed"}
		b.reportHeldRateLimit(q)
		if q.heldRateLimit == nil {
			t.Fatal("held event dropped")
		}
	})
	t.Run("a newer event replaces a held one", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		q := newQueryContext()
		b.handleRateLimitEvent(&recordingHost{}, q, RateLimitInfo{Status: "allowed", Utilization: fp(0.05)})
		b.handleRateLimitEvent(&recordingHost{}, q, RateLimitInfo{Status: "allowed", Utilization: fp(0.1)})
		if q.heldRateLimit == nil || *q.heldRateLimit.Utilization != 0.1 {
			t.Fatalf("held = %+v", q.heldRateLimit)
		}
	})
}

func TestHandleRateLimitEvent(t *testing.T) {
	useUTC(t)
	warn := func(u float64, thr float64) RateLimitInfo {
		return RateLimitInfo{Status: "allowed_warning", RateLimitType: "five_hour", Utilization: fp(u), SurpassedThreshold: fp(thr)}
	}
	t.Run("a rejection notifies with the reset time and is recorded", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		q, h := rateLimitQuery(), &recordingHost{}
		b.handleRateLimitEvent(h, q, RateLimitInfo{Status: "rejected", RateLimitType: "five_hour", ResetsAt: fp(1786141800)})
		want := []string{"warning: Claude subscription rate limit reached (five_hour) — resets at 10:30:00 PM"}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
		if q.rateLimitRejection == nil || q.rateLimitRejection.RateLimitType != "five_hour" || *q.rateLimitRejection.ResetsAt != 1786141800 {
			t.Fatalf("rejection = %+v", q.rateLimitRejection)
		}
	})
	t.Run("a rejection served by Extra Usage says requests are billed to it (pi-claude-bridge #201, #213)", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		h := &recordingHost{}
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "rejected", RateLimitType: "five_hour", ResetsAt: fp(1786141800), IsUsingOverage: true})
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "rejected", IsUsingOverage: true})
		want := []string{
			"warning: Claude subscription rate limit reached (five_hour) — requests are now billed to Extra Usage until 10:30:00 PM",
			"warning: Claude subscription rate limit reached (unknown) — requests are now billed to Extra Usage",
		}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("a rejection without type or reset says unknown", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		h := &recordingHost{}
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "rejected"})
		want := []string{"warning: Claude subscription rate limit reached (unknown) — resets at unknown"}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("warns once per 5% step and again when the threshold changes", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		q, h := newQueryContext(), &recordingHost{}
		for _, info := range []RateLimitInfo{warn(0.76, 0.75), warn(0.77, 0.75), warn(0.79, 0.75), warn(0.8, 0.75), warn(0.8, 0.9), warn(0.7, 0.9)} {
			b.handleRateLimitEvent(h, q, info)
		}
		want := []string{
			"warning: Claude rate limit warning: 76% used (five_hour)",
			"warning: Claude rate limit warning: 80% used (five_hour)",
			"warning: Claude rate limit warning: 80% used (five_hour)",
		}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("dedupes each limit on its own, across queries, and warns again after its reset (pi-claude-bridge #315)", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		h := &recordingHost{}
		warning := func(kind string, u float64, resetsAt *float64) RateLimitInfo {
			return RateLimitInfo{Status: "allowed_warning", RateLimitType: kind, Utilization: fp(u), ResetsAt: resetsAt, SurpassedThreshold: fp(0.75)}
		}
		weekly := 1791900000.0
		fiveHour := warning("five_hour", 0.88, fp(1791580200))
		for _, info := range []RateLimitInfo{fiveHour, warning("seven_day", 0.85, fp(weekly)), fiveHour} {
			b.handleRateLimitEvent(h, newQueryContext(), info)
		}
		for _, info := range []RateLimitInfo{
			fiveHour,
			{Status: "allowed", RateLimitType: "five_hour"},
			{Status: "rejected", RateLimitType: "seven_day_opus"},
			fiveHour,
			warning("seven_day", 0.86, nil),
			warning("seven_day", 0.86, fp(weekly)),
			warning("seven_day", 0.80, fp(weekly+7*86400)),
		} {
			b.handleRateLimitEvent(h, newQueryContext(), info)
		}
		want := []string{
			"warning: Claude rate limit warning: 88% used (five_hour)",
			"warning: Claude rate limit warning: 85% used (seven_day)",
			"warning: Claude subscription rate limit reached (seven_day_opus) — resets at unknown",
			"warning: Claude rate limit warning: 80% used (seven_day)",
		}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("a request billed to Extra Usage with no plan limit reached warns once per process", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		h := &recordingHost{}
		billed := RateLimitInfo{Status: "allowed", OverageInUse: true}
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "allowed"})
		b.handleRateLimitEvent(h, newQueryContext(), billed)
		b.handleRateLimitEvent(h, newQueryContext(), billed)
		// A rejected plan window served from Extra Usage has its own notice.
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "rejected", OverageInUse: true, IsUsingOverage: true})
		want := []string{
			"warning: Claude Code request billed to Extra Usage: " + thirdPartySuspect + ", or this model needs usage credits on your plan",
			"warning: Claude subscription rate limit reached (unknown) — requests are now billed to Extra Usage",
		}
		if !reflect.DeepEqual(h.notices, want) {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("Extra Usage the user chose for 1M is not reported", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		b.longContext.LongContextExtraUsage = true
		q, h := newQueryContext(), &recordingHost{}
		q.model = map[string]any{"id": "claude-sonnet-4-6"}
		b.handleRateLimitEvent(h, q, RateLimitInfo{Status: "allowed", OverageInUse: true})
		if len(h.notices) != 0 {
			t.Fatalf("notices = %q", h.notices)
		}
	})
	t.Run("the usage windows go to the footer status", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		h := &recordingHost{}
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "allowed", UnifiedWindows: map[string]*UsageWindow{
			"seven_day": {Utilization: fp(0.01)}, "five_hour": {Utilization: fp(0.146)}, "seven_day_opus": nil,
		}})
		if got := h.statuses[UsageStatusKey]; got != "Claude 5h 15% · 7d 1%" {
			t.Fatalf("status = %q", got)
		}
		b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "allowed"})
		if got := h.statuses[UsageStatusKey]; got != "Claude 5h 15% · 7d 1%" {
			t.Fatalf("an event without windows replaced the status: %q", got)
		}
	})
	t.Run("a notice with no host to show it is dropped", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		q := newQueryContext()
		b.handleRateLimitEvent(nil, q, RateLimitInfo{Status: "rejected"})
		if q.rateLimitRejection == nil {
			t.Fatal("the rejection must still be recorded")
		}
	})
}

// The rate_limit_event Claude Code sent in a recorded session carries the windows
// the footer status reads.
func TestRecordedRateLimitEventFeedsTheUsageStatus(t *testing.T) {
	data, err := os.ReadFile(fixtureDir + "text.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var frame map[string]any
		if json.Unmarshal([]byte(line), &frame) != nil || frame["type"] != "rate_limit_event" {
			continue
		}
		if got := usageStatus(parseRateLimitInfo(obj(frame["rate_limit_info"])).UnifiedWindows, time.Unix(1789760000, 0)); got != "5h 14% ↻2h · 7d 1% ↻3d" {
			t.Fatalf("status = %q", got)
		}
		return
	}
	t.Fatal("no rate_limit_event in the fixture")
}

// usageNow is when the get_usage reply below was taken.
var usageNow = time.Date(2026, 10, 27, 21, 18, 59, 0, time.UTC)

// usageFixture is a get_usage reply from Claude Code 2.1.311, trimmed to the fields
// planUsageStatus reads and with limits[] dropped, as the server sometimes sends it.
const usageFixture = `{"subscription_type":"max","rate_limits_available":true,"rate_limits":{
	"five_hour":{"utilization":6,"resets_at":"2026-10-28T00:50:00.266616+00:00","limit_dollars":null},
	"seven_day":{"utilization":76,"resets_at":"2026-10-28T06:00:00.266637+00:00","limit_dollars":null},
	"seven_day_opus":null,
	"model_scoped":[{"display_name":"Fable","utilization":99,"resets_at":"2026-10-28T06:00:00.266765+00:00"}],
	"cedar_ember":null}}`

func TestPlanUsageStatus(t *testing.T) {
	if got := planUsageStatus(json.RawMessage(usageFixture), usageNow); got != "5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h" {
		t.Fatalf("status = %q", got)
	}
	withReset := strings.Replace(usageFixture, `"cedar_ember":null`, `"cedar_ember":{"at_limit":false,"grants":[{"resets_total":1,"resets_left":1,"usable_now":true}]}`, 1)
	if got := planUsageStatus(json.RawMessage(withReset), usageNow); got != "5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h · reset available" {
		t.Fatalf("status = %q", got)
	}
	spent := strings.Replace(usageFixture, `"cedar_ember":null`, `"cedar_ember":{"grants":[{"resets_total":1,"resets_left":0}]}`, 1)
	if got := planUsageStatus(json.RawMessage(spent), usageNow); strings.Contains(got, "reset") {
		t.Fatalf("a spent grant shows as available: %q", got)
	}
	for _, raw := range []string{"", "null", `{"rate_limits":null}`, `{"rate_limits":{"five_hour":null,"model_scoped":[]}}`} {
		if got := planUsageStatus(json.RawMessage(raw), usageNow); got != "" {
			t.Fatalf("%s: status = %q", raw, got)
		}
	}
}

func TestShowUsagePrefersTheCLIsRows(t *testing.T) {
	windows := map[string]*UsageWindow{"five_hour": {Utilization: fp(0.05), ResetsAt: fp(float64(usageNow.Add(45 * time.Minute).Unix()))}}
	t.Run("the get_usage rows win", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		b.deps.Now = func() time.Time { return usageNow }
		c, h := newFakeClient(), &recordingHost{}
		c.usage = json.RawMessage(usageFixture)
		b.showUsage(h, c, windows)
		b.queries.Wait()
		if got := h.statuses[UsageStatusKey]; got != "Claude 5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h" {
			t.Fatalf("status = %q", got)
		}
	})
	t.Run("a failed get_usage falls back to the event's windows", func(t *testing.T) {
		b, _, _ := newTestBridge(t, false)
		b.deps.Now = func() time.Time { return usageNow }
		c, h := newFakeClient(), &recordingHost{}
		c.usageErr = errors.New("claude process closed before responding")
		b.showUsage(h, c, windows)
		b.queries.Wait()
		if got := h.statuses[UsageStatusKey]; got != "Claude 5h 5% ↻45m" {
			t.Fatalf("status = %q", got)
		}
	})
}

func TestResetsIn(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{-time.Minute, ""}, {0, ""}, {20 * time.Second, " ↻1m"}, {59 * time.Minute, " ↻59m"},
		{time.Hour, " ↻1h"}, {3*time.Hour + 31*time.Minute, " ↻3h"}, {47 * time.Hour, " ↻1d"}, {6*24*time.Hour + 23*time.Hour, " ↻6d"},
	} {
		if got := resetsIn(usageNow.Add(c.d), usageNow); got != c.want {
			t.Errorf("%v: %q, want %q", c.d, got, c.want)
		}
	}
	if got := resetsIn(time.Time{}, usageNow); got != "" {
		t.Errorf("unknown reset: %q", got)
	}
}

func TestFooterShowsThePlanAndFastModeBeforeTheUsage(t *testing.T) {
	b, _, _ := newTestBridge(t, false)
	h := &recordingHost{}
	b.SetFastMode(h, true)
	if got := h.statuses[UsageStatusKey]; got != "Claude fast" {
		t.Fatalf("fast mode alone: status = %q", got)
	}
	b.SetFastMode(h, false)
	if _, shown := h.statuses[UsageStatusKey]; shown {
		t.Fatalf("nothing to show left the entry: %q", h.statuses[UsageStatusKey])
	}

	b.plan = "max"
	b.OnSessionStart(h, "startup", "")
	if got := h.statuses[UsageStatusKey]; got != "Claude Max" {
		t.Fatalf("at session start: status = %q", got)
	}
	b.SetFastMode(h, true)
	b.handleRateLimitEvent(h, newQueryContext(), RateLimitInfo{Status: "allowed", UnifiedWindows: map[string]*UsageWindow{
		"five_hour": {Utilization: fp(0.146)},
	}})
	if got := h.statuses[UsageStatusKey]; got != "Claude Max · fast · 5h 15%" {
		t.Fatalf("with usage: status = %q", got)
	}
	b.SetFastMode(h, false)
	if got := h.statuses[UsageStatusKey]; got != "Claude Max · 5h 15%" {
		t.Fatalf("fast mode off keeps plan and usage: status = %q", got)
	}
}
