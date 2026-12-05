package context

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

// Root finds the repo root for dir, or dir itself outside a git repo.
func Root(dir string) string {
	if out, err := git(dir, "rev-parse", "--show-toplevel"); err == nil {
		return strings.TrimSpace(out)
	}
	abs, _ := filepath.Abs(dir)
	return abs
}

// WorkingDiff is the uncommitted diff of tracked files plus the names of new
// untracked files, with sensitive files left out.
func WorkingDiff(root string) string {
	out, err := git(root, "diff", "HEAD", "--no-color", "--no-ext-diff")
	if err != nil {
		// No commits yet.
		out, _ = git(root, "diff", "--no-color", "--no-ext-diff")
	}
	out = dropSensitiveFiles(out)
	untracked, _ := git(root, "ls-files", "--others", "--exclude-standard")
	var names []string
	for _, f := range strings.Split(strings.TrimSpace(untracked), "\n") {
		if f != "" && !IsSensitive(f) && !strings.HasPrefix(f, ".duck/") {
			names = append(names, f)
		}
	}
	if len(names) > 0 {
		out += "\nNew untracked files: " + strings.Join(names, ", ") + "\n"
	}
	return Redact(out)
}

var diffFileRe = regexp.MustCompile(`(?m)^diff --git a/(\S+) b/`)

func dropSensitiveFiles(diff string) string {
	locs := diffFileRe.FindAllStringSubmatchIndex(diff, -1)
	if len(locs) == 0 {
		return diff
	}
	var b strings.Builder
	b.WriteString(diff[:locs[0][0]])
	for i, loc := range locs {
		end := len(diff)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		if !IsSensitive(diff[loc[2]:loc[3]]) {
			b.WriteString(diff[loc[0]:end])
		}
	}
	return b.String()
}

// HeadVersion is the committed content of path, or "" if it has none.
func HeadVersion(root, rel string) string {
	out, err := git(root, "show", "HEAD:"+filepath.ToSlash(rel))
	if err != nil {
		return ""
	}
	return out
}

func HeadCommit(root string) string {
	out, _ := git(root, "rev-parse", "HEAD")
	return strings.TrimSpace(out)
}

// IsIgnored reports whether git ignores rel.
func IsIgnored(root, rel string) bool {
	cmd := exec.Command("git", "check-ignore", "-q", rel)
	cmd.Dir = root
	return cmd.Run() == nil
}

// FileDiff is a unified diff between two versions of one file.
func FileDiff(rel, before, after string) string {
	dir, err := os.MkdirTemp("", "duck-diff")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	os.WriteFile(a, []byte(before), 0o600)
	os.WriteFile(b, []byte(after), 0o600)
	cmd := exec.Command("git", "diff", "--no-index", "--no-color", "--no-ext-diff", "-U3", "a", "b")
	cmd.Dir = dir
	out, _ := cmd.Output() // exit code 1 means "differs"
	s := string(out)
	s = strings.Replace(s, "a/a", "a/"+rel, -1)
	s = strings.Replace(s, "b/b", "b/"+rel, -1)
	return s
}

var sensitiveRe = regexp.MustCompile(`(?i)(^|/)(\.env(\..*)?|.*\.pem|.*\.key|.*\.p12|.*\.pfx|id_rsa.*|id_ed25519.*|\.netrc|\.npmrc|\.pypirc|credentials(\.json)?|secrets?\.(ya?ml|json|toml))$`)

// IsSensitive reports files that are never sent to a provider.
func IsSensitive(rel string) bool {
	return sensitiveRe.MatchString(filepath.ToSlash(rel)) && !strings.HasSuffix(rel, ".env.example")
}

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9_\-]{20,}|sk-[A-Za-z0-9_\-]{32,}|tp-[A-Za-z0-9_\-]{24,})`),
	regexp.MustCompile(`\b(ghp|gho|ghu|ghs|github_pat)_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abpr]-[A-Za-z0-9-]{20,}`),
	regexp.MustCompile(`(?i)\b(api[_-]?key|secret|password|passwd|token)\b\s*[:=]\s*["'][^"'\s]{16,}["']`),
}

// FindSecret returns the first secret-looking string in text.
func FindSecret(text string) string {
	for _, re := range secretRes {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

// Redact hides secret-looking strings before text goes to a provider.
func Redact(text string) string {
	for _, re := range secretRes {
		text = re.ReplaceAllString(text, "[REDACTED]")
	}
	return text
}

var codeExt = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".py": true, ".rb": true,
	".rs": true, ".java": true, ".kt": true, ".swift": true, ".c": true, ".h": true, ".cc": true,
	".cpp": true, ".cs": true, ".php": true, ".lua": true, ".ex": true, ".exs": true, ".scala": true,
}

var symbolRe = regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:pub(?:\(crate\))?\s+)?(?:async\s+)?(func|type|class|def|function|interface|struct|enum|trait|impl|module|const|local function|fn)\s+(\(?[A-Za-z_][\w.]*(?:\)\s*[A-Za-z_]\w*)?)`)

// RepoMap is the file tree (respecting .gitignore) plus top-level symbols of
// the main source files.
func RepoMap(root string) string {
	out, err := git(root, "ls-files", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return ""
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSpace(out), "\n") {
		if f != "" && !IsSensitive(f) && !strings.HasPrefix(f, ".duck/") {
			files = append(files, f)
		}
	}
	var b strings.Builder
	b.WriteString("Files:\n")
	for i, f := range files {
		if i == 400 {
			b.WriteString("… and " + strconv.Itoa(len(files)-400) + " more\n")
			break
		}
		b.WriteString(f + "\n")
	}
	code := make([]string, 0, len(files))
	for _, f := range files {
		if codeExt[filepath.Ext(f)] && !strings.Contains(f, "_test.") && !strings.Contains(f, "vendor/") && !strings.Contains(f, "node_modules/") {
			code = append(code, f)
		}
	}
	// Shallow files first: entry points and top-level packages.
	sort.SliceStable(code, func(i, j int) bool { return strings.Count(code[i], "/") < strings.Count(code[j], "/") })
	if len(code) > 60 {
		code = code[:60]
	}
	b.WriteString("\nTop-level symbols:\n")
	for _, f := range code {
		data, err := os.ReadFile(filepath.Join(root, f))
		if err != nil || len(data) > 512<<10 {
			continue
		}
		var syms []string
		for _, line := range strings.Split(string(data), "\n") {
			if m := symbolRe.FindStringSubmatch(line); m != nil {
				syms = append(syms, m[1]+" "+m[2])
				if len(syms) == 20 {
					break
				}
			}
		}
		if len(syms) > 0 {
			b.WriteString(f + ": " + strings.Join(syms, ", ") + "\n")
		}
	}
	return b.String()
}
