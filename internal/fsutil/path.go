package fsutil

import (
	"os"
	"path/filepath"
	"strings"
)

const pathSep = string(filepath.Separator)

// ResolvePath expands environment variables and resolves relative paths against baseDir.
func ResolvePath(raw, baseDir string) string {
	s := expandEnvVars(TrimQuotesAndSpace(raw))
	if s == "" {
		return ""
	}

	s = filepath.FromSlash(s)
	if IsRelativePath(s) {
		if base := strings.TrimSpace(baseDir); base != "" {
			return filepath.Join(filepath.FromSlash(base), s)
		}
	}
	return filepath.Clean(s)
}

// ToPortablePath converts a path inside baseDir to a relative ".\..." form.
// Paths outside baseDir are returned unchanged (trimmed).
func ToPortablePath(raw, baseDir string) string {
	trimmed := TrimQuotesAndSpace(raw)
	if trimmed == "" {
		return ""
	}

	if portable, ok := RelInsideBaseDir(ResolvePath(trimmed, baseDir), baseDir); ok {
		return portable
	}
	return trimmed
}

// ResolveNearestDir returns the nearest existing directory for rawPath resolved against baseDir.
func ResolveNearestDir(rawPath, baseDir string) string {
	candidate := ResolvePath(rawPath, baseDir)
	if candidate == "" || !filepath.IsAbs(candidate) {
		return ""
	}

	for {
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			return candidate
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return ""
		}
		candidate = parent
	}
}

// TrimQuotesAndSpace trims surrounding whitespace and paired double quotes.
func TrimQuotesAndSpace(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// FileStem returns the base filename without its extension.
func FileStem(path string) string {
	if path == "" {
		return ""
	}
	base := filepath.Base(filepath.FromSlash(path))
	if base == "." || base == ".." || base == pathSep {
		return ""
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// IsRelativePath reports whether p is a true relative path (neither absolute, rooted, nor volume-prefixed).
func IsRelativePath(p string) bool {
	if p == "" {
		return false
	}
	p = filepath.FromSlash(p)
	return !filepath.IsAbs(p) &&
		filepath.VolumeName(p) == "" &&
		!strings.HasPrefix(p, pathSep)
}

// RelInsideBaseDir returns a ".\..." path if targetPath is strictly inside baseDir.
func RelInsideBaseDir(targetPath, baseDir string) (string, bool) {
	base := strings.TrimSpace(baseDir)
	if base == "" || targetPath == "" {
		return "", false
	}

	absBase, err := filepath.Abs(filepath.FromSlash(base))
	if err != nil {
		return "", false
	}
	absTarget, err := filepath.Abs(filepath.FromSlash(targetPath))
	if err != nil {
		return "", false
	}

	prefix := absBase
	if !strings.HasSuffix(prefix, pathSep) {
		prefix += pathSep
	}

	if len(absTarget) <= len(prefix) || !strings.EqualFold(absTarget[:len(prefix)], prefix) {
		return "", false
	}

	return "." + pathSep + absTarget[len(prefix):], true
}

func expandEnvVars(s string) string {
	if strings.IndexByte(s, '%') == -1 {
		return s
	}

	var sb strings.Builder
	sb.Grow(len(s) + 32)

	for i := 0; i < len(s); {
		pct := strings.IndexByte(s[i:], '%')
		if pct == -1 {
			sb.WriteString(s[i:])
			break
		}

		pct += i
		sb.WriteString(s[i:pct])

		nextPct := strings.IndexByte(s[pct+1:], '%')
		if nextPct == -1 {
			sb.WriteString(s[pct:])
			break
		}

		end := pct + 1 + nextPct
		varName := s[pct+1 : end]
		if varName != "" && !strings.ContainsAny(varName, `/\`) {
			if val, ok := os.LookupEnv(varName); ok {
				sb.WriteString(val)
				i = end + 1
				continue
			}
		}

		sb.WriteString(s[pct:end])
		i = end
	}

	return TrimQuotesAndSpace(sb.String())
}
