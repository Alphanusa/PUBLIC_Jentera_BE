package skill

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// MaxText is how long the guide itself may be, in bytes: a model reads all of it.
	MaxText = 64 << 10
	// maxSize is how large a skill may be with its files, in bytes. It has to fit into the
	// body of one request, also in base64.
	maxSize  = 2 << 20
	maxFiles = 200
)

// Content is a skill as a folder: the guide, which is its SKILL.md, and the files that the
// guide mentions, such as scripts and references.
type Content struct {
	Text  string `json:"text"`
	Files []File `json:"files"`
}

// File is one of the other files. One that is no text has Data instead of Text.
type File struct {
	Path string `json:"path"` // in the folder, with slashes
	Text string `json:"text"`
	Data []byte `json:"data"`
}

// bytes returns what is in the file.
func (f File) bytes() []byte {
	if f.Data != nil {
		return f.Data
	}
	return []byte(f.Text)
}

// The ends of the names of programs, for systems that go by them.
var programs = []string{".sh", ".bash", ".zsh", ".fish", ".py", ".js", ".mjs", ".cjs", ".ts", ".rb", ".pl", ".php", ".lua", ".r", ".jl", ".go",
	".ps1", ".psm1", ".bat", ".cmd", ".vbs", ".exe", ".dll", ".so", ".dylib", ".jar", ".wasm"}

// Script reports whether the file is something to run, and not only to read. It is a hint
// for the person who decides about the skill, because any file can be run in some way.
func (f File) Script() bool {
	start := f.bytes()
	return slices.Contains(programs, strings.ToLower(path.Ext(f.Path))) || bytes.HasPrefix(start, []byte("#!")) ||
		bytes.HasPrefix(start, []byte("\x7fELF")) || bytes.HasPrefix(start, []byte("MZ"))
}

// MarshalJSON adds what a reader wants to know before they open the file.
func (f File) MarshalJSON() ([]byte, error) {
	shown := struct {
		Path   string  `json:"path"`
		Text   *string `json:"text,omitempty"`
		Data   []byte  `json:"data,omitempty"`
		Size   int     `json:"size"`
		Script bool    `json:"script"`
	}{f.Path, &f.Text, f.Data, len(f.bytes()), f.Script()}
	if f.Data != nil {
		shown.Text = nil
	}
	return json.Marshal(shown)
}

func (c Content) scripts() bool { return slices.ContainsFunc(c.Files, File.Script) }

// clean checks the content and brings it into the form that is stored.
func (c Content) clean() (Content, error) {
	isText := func(text string) bool { return utf8.ValidString(text) && !strings.ContainsRune(text, 0) }
	lines := func(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }
	done := Content{Text: strings.TrimSpace(lines(c.Text)), Files: make([]File, 0, len(c.Files))}
	if done.Text == "" || len(done.Text) > MaxText || !isText(done.Text) {
		return done, bad("Isi skill wajib berupa teks, paling besar 64 KB")
	}
	if len(c.Files) > maxFiles {
		return done, bad("Satu skill paling banyak berisi 200 file")
	}
	size, seen := len(done.Text), map[string]bool{"skill.md": true}
	for _, f := range c.Files {
		name := strings.ToLower(f.Path) // Windows and macOS know no difference
		if !validPath(f.Path) || seen[name] {
			return done, bad("Path file tidak bisa dipakai di dalam skill: " + f.Path)
		}
		seen[name] = true
		if data := f.bytes(); isText(string(data)) { // one form for the same file, however it came
			f.Text, f.Data = string(data), nil
		} else {
			f.Text, f.Data = "", data
		}
		size += len(f.bytes())
		done.Files = append(done.Files, f)
	}
	for name := range seen {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if seen[dir] {
				return done, bad("Ada file dan folder dengan nama yang sama di dalam skill: " + dir)
			}
		}
	}
	if size > maxSize {
		return done, bad("Skill terlalu besar. Batasnya 2 MB untuk semua filenya")
	}
	slices.SortFunc(done.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return done, nil
}

var (
	matterPattern = regexp.MustCompile(`(?s)^---[ \t]*\n(.*?)\n---[ \t]*(?:\n|$)`)
	fieldPattern  = regexp.MustCompile(`^([\w-]+):[ \t]*(.*)$`)
	blockPattern  = regexp.MustCompile(`^[>|][+-]?\d?$`)
)

// frontMatter splits the fields at the top of a SKILL.md from its text. It reads only what
// skills use of YAML: a value on one line, in quotes or not, and one that goes on in the
// lines below. The web app reads the folder of a person in the same way.
func frontMatter(source string) (fields map[string]string, text string) {
	source = strings.ReplaceAll(strings.TrimPrefix(source, "\uFEFF"), "\r\n", "\n")
	fields = map[string]string{}
	found := matterPattern.FindStringSubmatch(source)
	if found == nil {
		return fields, source
	}
	key := ""
	for line := range strings.SplitSeq(found[1], "\n") {
		if start := fieldPattern.FindStringSubmatch(line); start != nil {
			key = start[1]
			if fields[key] = strings.TrimSpace(start[2]); blockPattern.MatchString(fields[key]) {
				fields[key] = ""
			}
		} else if key != "" && strings.TrimLeft(line, " \t") != line {
			fields[key] = strings.TrimSpace(fields[key] + " " + strings.TrimSpace(line))
		}
	}
	for name, value := range fields {
		if len(value) < 2 || value[0] != value[len(value)-1] {
			continue
		}
		switch inside := value[1 : len(value)-1]; value[0] {
		case '\'':
			fields[name] = strings.ReplaceAll(inside, "''", "'")
		case '"':
			fields[name] = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(inside)
		}
	}
	return fields, source[len(found[0]):]
}

// validPath reports whether a file can have this path in a folder on every system. It never
// leads out of the folder.
func validPath(p string) bool {
	if !fs.ValidPath(p) || p == "." || len(p) > 200 || strings.ContainsAny(p, `\:*?"<>|`) || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasSuffix(part, ".") || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}
