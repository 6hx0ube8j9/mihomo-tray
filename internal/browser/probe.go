package browser

import (
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Family uint8

const (
	FamilyUnknown Family = iota
	FamilyChromium
	FamilyGecko
)

type Info struct {
	Path   string
	Family Family
}

const (
	maxProbeCacheEntries = 64
	maxVersionSubDirs    = 8
	maxStubPESize        = 16 * 1024 * 1024
)

var (
	helperExactNames = map[string]struct{}{
		"setup":                 {},
		"chrmstp":               {},
		"elevation_service":     {},
		"plugin-container":      {},
		"pingsender":            {},
		"minidump-analyzer":     {},
		"default-browser-agent": {},
		"maintenanceservice":    {},
	}

	helperNameTokens = [...]string{
		"webview",
		"crash",
		"updater",
		"autoupdate",
		"installer",
		"helper",
		"pwa_launcher",
	}

	chromiumDirMarkers = [...]string{
		"chrome_elf.dll",
		"msedge_elf.dll",
		"opera_elf.dll",
		"chrome.dll",
		"msedge.dll",
	}
)

type probeCacheKey struct {
	path    string
	size    int64
	modTime int64
}

type chromiumCandidate struct {
	path string
	tag  string
}

var (
	probeCacheMu sync.RWMutex
	probeCache   = make(map[probeCacheKey]Family, 16)

	candidatesOnce     sync.Once
	standardCandidates []chromiumCandidate

	detectOnce          sync.Once
	defaultChromiumPath string
	defaultChromiumTag  string
)

func Probe(exePath, baseDir string) (Info, bool) {
	resolved := ResolvePath(exePath, baseDir)
	fi, ok := statExecutable(resolved)
	if !ok {
		return Info{}, false
	}

	if isHelperExecutable(filepath.Base(resolved)) {
		return Info{Path: resolved, Family: FamilyUnknown}, true
	}

	key := probeCacheKey{
		path:    strings.ToLower(resolved),
		size:    fi.Size(),
		modTime: fi.ModTime().UnixNano(),
	}

	probeCacheMu.RLock()
	cached, hit := probeCache[key]
	probeCacheMu.RUnlock()
	if hit {
		return Info{Path: resolved, Family: cached}, true
	}

	family := inspectExecutable(resolved, fi.Size())

	probeCacheMu.Lock()
	if len(probeCache) >= maxProbeCacheEntries {
		clear(probeCache)
	}
	probeCache[key] = family
	probeCacheMu.Unlock()

	return Info{Path: resolved, Family: family}, true
}

func DetectChromium() (path, dataDir string) {
	detectOnce.Do(func() {
		for _, c := range standardCandidatesList() {
			if _, ok := statExecutable(c.path); ok {
				defaultChromiumPath = c.path
				defaultChromiumTag = c.tag
				return
			}
		}
	})
	return defaultChromiumPath, defaultChromiumTag
}

// ResolveDataDir returns a stable profile directory name for exePath:
// standard browsers map to their short tag, portable/relative paths hash the relative path
// so cache survives drive-letter changes, and external custom paths derive a prefix+hash name.
func ResolveDataDir(exePath, baseDir string) string {
	trimmed := trimQuotesAndSpace(exePath)
	resolved := ResolvePath(trimmed, baseDir)
	if resolved == "" {
		return ""
	}

	cleanPath := filepath.Clean(resolved)
	if tag, ok := matchStandardChromium(cleanPath); ok {
		return tag
	}

	hashKey := cleanPath
	if portable, ok := relInsideBaseDir(cleanPath, baseDir); ok {
		hashKey = portable
	} else if !strings.Contains(trimmed, "%") {
		if slashNormalized := filepath.FromSlash(trimmed); isRelativePath(slashNormalized) {
			hashKey = filepath.Clean(slashNormalized)
		}
	}

	prefix := sanitizePrefix(cleanPath)
	sum := sha256.Sum256([]byte(strings.ToLower(hashKey)))

	var hexBuf [16]byte
	hex.Encode(hexBuf[:], sum[:8])
	return prefix + "_" + string(hexBuf[:])
}

func inspectExecutable(resolvedPath string, size int64) Family {
	realPath := resolvedPath
	if target, err := filepath.EvalSymlinks(resolvedPath); err == nil && target != "" {
		realPath = target
	}

	if realPath != resolvedPath && isHelperExecutable(filepath.Base(realPath)) {
		return FamilyUnknown
	}

	dir := filepath.Dir(realPath)
	if isElectronDir(dir) {
		return FamilyUnknown
	}

	if size > 0 && size <= maxStubPESize {
		if family := probePEImports(realPath); family != FamilyUnknown {
			return family
		}
	}

	return probeDirArtifacts(dir)
}

func probePEImports(exePath string) Family {
	f, err := pe.Open(exePath)
	if err != nil {
		return FamilyUnknown
	}
	defer f.Close()

	libs, err := f.ImportedLibraries()
	if err != nil {
		return FamilyUnknown
	}

	for _, lib := range libs {
		lower := strings.ToLower(lib)
		if strings.HasSuffix(lower, "_elf.dll") {
			return FamilyChromium
		}
		if lower == "mozglue.dll" {
			return FamilyGecko
		}
	}
	return FamilyUnknown
}

func probeDirArtifacts(dir string) Family {
	if dir == "" {
		return FamilyUnknown
	}
	if hasGeckoDirMarker(dir) {
		return FamilyGecko
	}
	if hasChromiumDirMarker(dir) {
		return FamilyChromium
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return FamilyUnknown
	}

	checked := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		checked++
		if checked > maxVersionSubDirs {
			break
		}
		if hasChromiumDirMarker(filepath.Join(dir, name)) {
			return FamilyChromium
		}
	}
	return FamilyUnknown
}

func isHelperExecutable(baseName string) bool {
	stem := strings.TrimSuffix(strings.ToLower(baseName), ".exe")
	if _, ok := helperExactNames[stem]; ok {
		return true
	}
	if strings.HasSuffix(stem, "_proxy") || strings.HasSuffix(stem, "_stub") {
		return true
	}
	for _, token := range helperNameTokens {
		if strings.Contains(stem, token) {
			return true
		}
	}
	return false
}

func isElectronDir(dir string) bool {
	return fileExists(filepath.Join(dir, "resources", "app.asar")) ||
		fileExists(filepath.Join(dir, "resources", "electron.asar"))
}

func hasGeckoDirMarker(dir string) bool {
	return fileExists(filepath.Join(dir, "xul.dll")) &&
		fileExists(filepath.Join(dir, "application.ini"))
}

func hasChromiumDirMarker(dir string) bool {
	for _, marker := range chromiumDirMarkers {
		if fileExists(filepath.Join(dir, marker)) {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func statExecutable(resolvedPath string) (os.FileInfo, bool) {
	if resolvedPath == "" || !strings.EqualFold(filepath.Ext(resolvedPath), ".exe") {
		return nil, false
	}
	fi, err := os.Stat(resolvedPath)
	if err != nil || fi.IsDir() {
		return nil, false
	}
	return fi, true
}

func standardCandidatesList() []chromiumCandidate {
	candidatesOnce.Do(func() {
		pf86 := os.Getenv("ProgramFiles(x86)")
		pf := os.Getenv("ProgramFiles")
		localApp := os.Getenv("LocalAppData")

		raw := []struct {
			root string
			sub  string
			tag  string
		}{
			{pf86, `Microsoft\Edge\Application\msedge.exe`, "edge"},
			{pf, `Microsoft\Edge\Application\msedge.exe`, "edge"},
			{localApp, `Microsoft\Edge\Application\msedge.exe`, "edge"},
			{pf, `Google\Chrome\Application\chrome.exe`, "chrome"},
			{pf86, `Google\Chrome\Application\chrome.exe`, "chrome"},
			{localApp, `Google\Chrome\Application\chrome.exe`, "chrome"},
			{pf, `BraveSoftware\Brave-Origin\Application\brave.exe`, "brave-origin"},
			{localApp, `BraveSoftware\Brave-Origin\Application\brave.exe`, "brave-origin"},
			{localApp, `imput\Helium\Application\chrome.exe`, "helium"},
			{pf, `imput\Helium\Application\chrome.exe`, "helium"},
			{pf, `BraveSoftware\Brave-Browser\Application\brave.exe`, "brave"},
			{localApp, `BraveSoftware\Brave-Browser\Application\brave.exe`, "brave"},
			{localApp, `Vivaldi\Application\vivaldi.exe`, "vivaldi"},
			{pf, `Vivaldi\Application\vivaldi.exe`, "vivaldi"},
			{pf86, `Vivaldi\Application\vivaldi.exe`, "vivaldi"},
			{pf, `Samsung\Internet\Application\samsunginternet.exe`, "samsung"},
			{localApp, `Samsung\Internet\Application\samsunginternet.exe`, "samsung"},
		}

		standardCandidates = make([]chromiumCandidate, 0, len(raw))
		for _, c := range raw {
			if c.root != "" {
				standardCandidates = append(standardCandidates, chromiumCandidate{
					path: filepath.Clean(filepath.Join(c.root, c.sub)),
					tag:  c.tag,
				})
			}
		}
	})
	return standardCandidates
}

func matchStandardChromium(cleanPath string) (string, bool) {
	candidates := standardCandidatesList()
	for _, c := range candidates {
		if strings.EqualFold(cleanPath, c.path) {
			return c.tag, true
		}
	}

	if target, err := filepath.EvalSymlinks(cleanPath); err == nil && target != "" {
		realPath := filepath.Clean(target)
		if !strings.EqualFold(realPath, cleanPath) {
			for _, c := range candidates {
				if strings.EqualFold(realPath, c.path) {
					return c.tag, true
				}
			}
		}
	}

	return "", false
}

func sanitizePrefix(exePath string) string {
	base := filepath.Base(exePath)
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	base = strings.ToLower(base)

	var sb strings.Builder
	for i := 0; i < len(base); i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			sb.WriteByte(c)
		}
	}

	if sb.Len() == 0 {
		return "browser"
	}
	return sb.String()
}
