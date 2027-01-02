package ai

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// shown writes limits as "42 until TIME, 7, Name: - 64".
func shown(l *Limits) string {
	if l == nil {
		return "unknown"
	}
	one := func(l *Limit) string {
		switch {
		case l == nil:
			return "-"
		case l.ResetsAt == nil:
			return fmt.Sprint(l.UsedPercent)
		}
		return fmt.Sprint(l.UsedPercent, " until ", l.ResetsAt.UTC().Format("2006-01-02T15:04"))
	}
	all := []string{one(l.FiveHour), one(l.SevenDay)}
	for _, m := range l.Models {
		all = append(all, m.Name+": "+one(m.FiveHour)+" "+one(m.SevenDay))
	}
	return strings.Join(all, ", ")
}

// TestClaudeLimits uses the shape of SDKControlGetUsageResponse in the official Agent SDK.
func TestClaudeLimits(t *testing.T) {
	for _, test := range []struct{ name, answer, want string }{
		{"a subscription", `{"subtype":"success","request_id":"1","response":{"subscription_type":"max","rate_limits_available":true,"rate_limits":{
			"five_hour":{"utilization":42,"utilization_precise":41.9,"resets_at":"2027-01-02T05:00:00.123+00:00"},"seven_day":{"utilization":7,"resets_at":null},"seven_day_opus":null,
			"model_scoped":[{"display_name":"Fable","utilization":64,"resets_at":"2027-01-06T00:00:00Z"},{"display_name":"Baru","utilization":null,"resets_at":null}],"extra_usage":null}}}`,
			"42 until 2027-01-02T05:00, 7, Fable: - 64 until 2027-01-06T00:00"},
		{"an API key", `{"subtype":"success","request_id":"1","response":{"subscription_type":null,"rate_limits_available":false,"rate_limits":null}}`, "unknown"},
		{"nothing known", `{"subtype":"success","request_id":"1","response":{"rate_limits":{"five_hour":{"utilization":null,"resets_at":null}}}}`, "unknown"},
		{"a version without this request", `{"subtype":"error","request_id":"1","error":"Unsupported control request"}`, "claude: Unsupported control request"},
	} {
		home := t.TempDir()
		path := filepath.Join(home, "claude")
		answer := strings.Join(strings.Fields(`{"type":"control_response","response":`+test.answer+"}"), " ")
		script := "#!/bin/sh\nread -r request\ncase $request in *'\"subtype\":\"get_usage\"'*) ;; *) exit 1 ;; esac\n" +
			"echo '{\"type\":\"system\"}'\nprintf '%s\\n' " + server.Quote(answer) + "\ncat >/dev/null\n"
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		limits, err := program{provider: Claude, path: path}.claudeLimits(t.Context(), here{home})
		got := shown(limits)
		if err != nil {
			got = err.Error()
		}
		if got != test.want {
			t.Errorf("%s: %s, want %s", test.name, got, test.want)
		}
	}
}

func TestCodexLimits(t *testing.T) {
	for _, test := range []struct{ name, answer, want string }{
		{"a limit for one model", `{"rateLimits":{"limitId":"codex","limitName":null,"primary":{"usedPercent":42,"windowDurationMins":300,"resetsAt":1798866000},"secondary":{"usedPercent":7,"windowDurationMins":10080,"resetsAt":null}},
			"rateLimitsByLimitId":{"codex":{"limitName":null,"primary":{"usedPercent":42,"windowDurationMins":300}},
			"codex_spark":{"limitName":"Spark","primary":{"usedPercent":90,"windowDurationMins":300,"resetsAt":null},"secondary":null},"empty":{"limitName":"Kosong","primary":null,"secondary":null}}}`,
			"42 until 2027-01-02T05:00, 7, Spark: 90 -"},
		{"only a week", `{"rateLimits":{"primary":{"usedPercent":3,"windowDurationMins":10080,"resetsAt":null},"secondary":null},"rateLimitsByLimitId":null}`, "-, 3"},
		{"nothing known", `{"rateLimits":{"primary":null,"secondary":null}}`, "unknown"},
	} {
		if got := shown(codexLimits(json.RawMessage(test.answer))); got != test.want {
			t.Errorf("%s: %s, want %s", test.name, got, test.want)
		}
	}
}
