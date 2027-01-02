package ai

import (
	"regexp"
	"strings"
)

// Result is one thing that the work of an agent left behind. The agent lists them at the
// end of its report, as role.Worker tells it. They are what it says, not proof.
type Result struct {
	Kind string `json:"kind"` // commit, pr, file, or test
	Text string `json:"text"` // of a pr only its address
}

const (
	maxResults = 30
	maxResult  = 300 // characters
)

// Models like to put such a list in bold or a name in backticks.
var (
	resultLine = regexp.MustCompile("(?m)^[ \t]*[-*][ \t]+[*`]*([Cc]ommit|PR|pr|[Ff]ile|[Tt]est)[*`]*:[*`]*[ \t]+(.*[^ \t\r\n])")
	commitHash = regexp.MustCompile(`^[0-9a-f]{7,64}\b`)
	webAddress = regexp.MustCompile(`https?://[^\s<>()\[\]"]+`)
)

// listed returns the results in a report. A line such as "commit: none" is no result.
func listed(report string) []Result {
	var results []Result
	for _, line := range resultLine.FindAllStringSubmatch(report, -1) {
		r := Result{strings.ToLower(line[1]), strings.ReplaceAll(line[2], "`", "")}
		switch r.Kind {
		case "commit":
			if !commitHash.MatchString(r.Text) {
				continue
			}
		case "pr":
			if r.Text = strings.TrimRight(webAddress.FindString(r.Text), ".,;*"); r.Text == "" {
				continue
			}
		}
		if text := []rune(r.Text); len(text) > maxResult {
			r.Text = string(text[:maxResult-1]) + "…"
		}
		if results = append(results, r); len(results) == maxResults {
			break
		}
	}
	return results
}

// Results returns what the last of the runs that listed something left behind, of runs with
// the newest first.
func Results(runs []RunRecord) []Result {
	for i := range runs {
		if len(runs[i].Results) > 0 {
			return runs[i].Results
		}
	}
	return []Result{}
}
