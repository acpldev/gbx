// Package skills embeds and manages GBX's modular platform Agent Skills
// (SKILL.md + optional helper scripts) across Grok Build, Codex, Claude Code,
// and standard ~/.agents/skills directories.
package skills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/acpldev/gbx/internal/fsutil"
)

//go:embed all:bundled
var bundledFS embed.FS

const (
	manifestFilename = ".gbx-skill.json"
	managedByGBX     = "gbx"
)

// InstallState describes the on-disk state of a bundled skill in a target directory.
type InstallState string

const (
	StateNotInstalled InstallState = "not_installed"
	StateInstalled    InstallState = "installed"
	StateOutdated     InstallState = "outdated"
	StateModified     InstallState = "modified"
)

// Skill describes one bundled GBX Agent Skill.
type Skill struct {
	Name         string   `json:"name"`
	Category     string   `json:"category"`
	Aliases      []string `json:"aliases,omitempty"`
	Description  string   `json:"description"`
	Files        []string `json:"files"`
	bundledOrder int
}

// Target represents a destination skills root directory.
type Target struct {
	Name  string `json:"name"`
	Scope string `json:"scope"` // "user", "project", or "custom"
	Dir   string `json:"dir"`
}

// ActionResult reports the outcome of installing, updating, or removing one skill in one target.
type ActionResult struct {
	Skill        string `json:"skill"`
	Target       Target `json:"target"`
	Outcome      string `json:"outcome"` // installed, updated, up_to_date, skipped_modified, skipped_unmanaged, removed, not_installed
	Path         string `json:"path"`
	FilesWritten int    `json:"files_written,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// CustomSkill describes a non-bundled user-authored skill found in a target directory.
type CustomSkill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Target      Target `json:"target"`
	Path        string `json:"path"`
}

type skillManifest struct {
	ManagedBy string            `json:"managed_by"`
	Name      string            `json:"name"`
	Files     map[string]string `json:"files"`
}

type skillMeta struct {
	category string
	aliases  []string
	order    int
}

var bundledCatalogMeta = map[string]skillMeta{
	"gbx-android":      {category: "mobile", aliases: []string{"android"}, order: 1},
	"gbx-ios":          {category: "mobile", aliases: []string{"ios"}, order: 2},
	"gbx-macos":        {category: "desktop", aliases: []string{"macos", "mac"}, order: 3},
	"gbx-windows":      {category: "desktop", aliases: []string{"windows", "win"}, order: 4},
	"gbx-chrome":       {category: "browser", aliases: []string{"chrome", "web", "browser"}, order: 5},
	"gbx-local-coding": {category: "coding", aliases: []string{"local-coding", "coding"}, order: 6},
}

var validSkillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// DefaultTargets are used when the caller does not pass --target or --dir.
// Grok Build reads ~/.grok/skills and standard agent runtimes (Grok, Codex,
// Antigravity, Cursor, OpenCode) read ~/.agents/skills.
var DefaultTargets = []string{"grok", "agents"}

// AllTargetNames lists every named target understood by ResolveTargets.
var AllTargetNames = []string{"grok", "agents", "codex", "claude"}

// Catalog returns all bundled GBX skills in deterministic display order.
func Catalog() ([]Skill, error) {
	entries, err := fs.ReadDir(bundledFS, "bundled")
	if err != nil {
		return nil, fmt.Errorf("read embedded skills: %w", err)
	}
	var out []Skill
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !validSkillNameRe.MatchString(name) {
			continue
		}
		skill, err := loadBundledSkill(name)
		if err != nil {
			return nil, err
		}
		out = append(out, skill)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].bundledOrder != out[j].bundledOrder {
			return out[i].bundledOrder < out[j].bundledOrder
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func loadBundledSkill(name string) (Skill, error) {
	root := path.Join("bundled", name)
	skillMDPath := path.Join(root, "SKILL.md")
	mdBytes, err := fs.ReadFile(bundledFS, skillMDPath)
	if err != nil {
		return Skill{}, fmt.Errorf("bundled skill %q missing SKILL.md: %w", name, err)
	}
	fmName, fmDesc := parseFrontmatter(string(mdBytes))
	if fmName != "" && fmName != name {
		return Skill{}, fmt.Errorf("bundled skill %q frontmatter name mismatch: %q", name, fmName)
	}

	var files []string
	err = fs.WalkDir(bundledFS, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, root+"/")
		if rel == "" || strings.HasPrefix(rel, ".") || strings.Contains(rel, "..") {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return Skill{}, fmt.Errorf("walk bundled skill %q: %w", name, err)
	}
	sort.Strings(files)

	meta := bundledCatalogMeta[name]
	order := meta.order
	if order == 0 {
		order = 999
	}
	cat := meta.category
	if cat == "" {
		cat = "general"
	}
	return Skill{
		Name:         name,
		Category:     cat,
		Aliases:      append([]string(nil), meta.aliases...),
		Description:  fmDesc,
		Files:        files,
		bundledOrder: order,
	}, nil
}

// Lookup resolves a bundled skill by canonical name or short alias (e.g. "android" -> "gbx-android").
func Lookup(nameOrAlias string) (Skill, bool, error) {
	q := strings.ToLower(strings.TrimSpace(nameOrAlias))
	if q == "" {
		return Skill{}, false, nil
	}
	cat, err := Catalog()
	if err != nil {
		return Skill{}, false, err
	}
	for _, s := range cat {
		if strings.ToLower(s.Name) == q {
			return s, true, nil
		}
		for _, a := range s.Aliases {
			if strings.ToLower(a) == q {
				return s, true, nil
			}
		}
	}
	return Skill{}, false, nil
}

// ResolveSelection resolves CLI skill arguments (names, short aliases, or "all").
// An empty list selects all bundled skills.
func ResolveSelection(args []string) ([]Skill, error) {
	cat, err := Catalog()
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return cat, nil
	}
	byKey := make(map[string]Skill, len(cat)*2)
	var names []string
	for _, s := range cat {
		byKey[strings.ToLower(s.Name)] = s
		names = append(names, s.Name)
		for _, a := range s.Aliases {
			byKey[strings.ToLower(a)] = s
		}
	}

	seen := map[string]bool{}
	var selected []Skill
	for _, raw := range args {
		for _, token := range strings.Split(raw, ",") {
			key := strings.ToLower(strings.TrimSpace(token))
			if key == "" {
				continue
			}
			if key == "all" {
				return cat, nil
			}
			s, ok := byKey[key]
			if !ok {
				return nil, fmt.Errorf("unknown skill %q (available: %s)", token, strings.Join(names, ", "))
			}
			if !seen[s.Name] {
				seen[s.Name] = true
				selected = append(selected, s)
			}
		}
	}
	if len(selected) == 0 {
		return cat, nil
	}
	return selected, nil
}

// ReadSkillMarkdown returns the full SKILL.md content for a bundled skill.
func ReadSkillMarkdown(name string) (string, error) {
	s, ok, err := Lookup(name)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("unknown skill %q", name)
	}
	data, err := fs.ReadFile(bundledFS, path.Join("bundled", s.Name, "SKILL.md"))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ResolveTargets resolves named agent skill targets ("grok", "agents", "codex", "claude", "all"),
// project-local mode (--project), or an explicit custom directory (--dir).
func ResolveTargets(targetSpecs []string, project bool, customDir string, cwd string) ([]Target, error) {
	customDir = strings.TrimSpace(customDir)
	if customDir != "" {
		if project || len(targetSpecs) > 0 {
			return nil, errors.New("--dir cannot be combined with --target or --project")
		}
		expanded, err := expandHomePath(customDir)
		if err != nil {
			return nil, err
		}
		abs, err := filepath.Abs(expanded)
		if err != nil {
			return nil, fmt.Errorf("resolve directory %q: %w", customDir, err)
		}
		return []Target{{Name: "custom", Scope: "custom", Dir: abs}}, nil
	}

	var tokens []string
	if len(targetSpecs) == 0 {
		tokens = append(tokens, DefaultTargets...)
	} else {
		for _, spec := range targetSpecs {
			for _, part := range strings.Split(spec, ",") {
				t := strings.ToLower(strings.TrimSpace(part))
				if t == "" {
					continue
				}
				if t == "all" {
					tokens = append(tokens, AllTargetNames...)
				} else {
					tokens = append(tokens, t)
				}
			}
		}
	}
	if len(tokens) == 0 {
		tokens = append(tokens, DefaultTargets...)
	}

	var baseDir string
	scope := "user"
	if project {
		scope = "project"
		if strings.TrimSpace(cwd) == "" {
			var err error
			cwd, err = os.Getwd()
			if err != nil {
				return nil, fmt.Errorf("resolve working directory: %w", err)
			}
		}
		absCwd, err := filepath.Abs(cwd)
		if err != nil {
			return nil, fmt.Errorf("resolve working directory: %w", err)
		}
		baseDir = absCwd
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		baseDir = home
	}

	seenName := map[string]bool{}
	seenDir := map[string]bool{}
	var targets []Target
	for _, name := range tokens {
		if seenName[name] {
			continue
		}
		dir, err := resolveNamedTargetDir(name, project, baseDir)
		if err != nil {
			return nil, err
		}
		seenName[name] = true
		cleanDir := filepath.Clean(dir)
		if seenDir[cleanDir] {
			continue
		}
		seenDir[cleanDir] = true
		targets = append(targets, Target{
			Name:  name,
			Scope: scope,
			Dir:   cleanDir,
		})
	}
	return targets, nil
}

func resolveNamedTargetDir(name string, project bool, baseDir string) (string, error) {
	switch name {
	case "grok":
		if !project {
			if gh := strings.TrimSpace(os.Getenv("GROK_HOME")); gh != "" {
				exp, err := expandHomePath(gh)
				if err != nil {
					return "", err
				}
				return filepath.Join(exp, "skills"), nil
			}
		}
		return filepath.Join(baseDir, ".grok", "skills"), nil
	case "agents":
		return filepath.Join(baseDir, ".agents", "skills"), nil
	case "codex":
		if !project {
			if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" {
				exp, err := expandHomePath(ch)
				if err != nil {
					return "", err
				}
				return filepath.Join(exp, "skills"), nil
			}
		}
		return filepath.Join(baseDir, ".codex", "skills"), nil
	case "claude":
		return filepath.Join(baseDir, ".claude", "skills"), nil
	default:
		return "", fmt.Errorf("unknown target %q (supported: %s, all)", name, strings.Join(AllTargetNames, ", "))
	}
}

func expandHomePath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func bundledFileChecksums(skill Skill) (map[string]string, map[string][]byte, error) {
	sums := make(map[string]string, len(skill.Files))
	contents := make(map[string][]byte, len(skill.Files))
	for _, rel := range skill.Files {
		data, err := fs.ReadFile(bundledFS, path.Join("bundled", skill.Name, rel))
		if err != nil {
			return nil, nil, fmt.Errorf("read embedded file %s/%s: %w", skill.Name, rel, err)
		}
		h := sha256.Sum256(data)
		sums[rel] = hex.EncodeToString(h[:])
		contents[rel] = data
	}
	return sums, contents, nil
}

func sha256File(p string) (string, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing symlink inside skill directory: %s", p)
	}
	if info.IsDir() {
		return "", fmt.Errorf("expected file, found directory: %s", p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]), nil
}

func readManifest(skillDir string) (*skillManifest, error) {
	mp := filepath.Join(skillDir, manifestFilename)
	info, err := os.Lstat(mp)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing symlink manifest: %s", mp)
	}
	data, err := os.ReadFile(mp)
	if err != nil {
		return nil, err
	}
	var m skillManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil
	}
	if m.ManagedBy != managedByGBX || m.Name == "" || len(m.Files) == 0 {
		return nil, nil
	}
	return &m, nil
}

// Inspect checks whether a bundled skill is installed, up to date, outdated, or locally modified.
func Inspect(skill Skill, target Target) (InstallState, error) {
	if !validSkillNameRe.MatchString(skill.Name) {
		return "", fmt.Errorf("invalid skill name %q", skill.Name)
	}
	skillDir := filepath.Join(target.Dir, skill.Name)
	info, err := os.Lstat(skillDir)
	if err != nil {
		if os.IsNotExist(err) {
			return StateNotInstalled, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return StateModified, nil
	}

	manifest, err := readManifest(skillDir)
	if err != nil || manifest == nil || manifest.Name != skill.Name {
		return StateModified, nil
	}

	// Verify whether the user edited or deleted any previously installed managed file.
	for rel, expectedSum := range manifest.Files {
		fp := filepath.Join(skillDir, filepath.FromSlash(rel))
		gotSum, err := sha256File(fp)
		if err != nil || gotSum != expectedSum {
			return StateModified, nil
		}
	}

	bundledSums, _, err := bundledFileChecksums(skill)
	if err != nil {
		return "", err
	}
	if len(manifest.Files) != len(bundledSums) {
		return StateOutdated, nil
	}
	for rel, bundledSum := range bundledSums {
		if manifest.Files[rel] != bundledSum {
			return StateOutdated, nil
		}
	}
	return StateInstalled, nil
}

// Install installs or updates a bundled skill into target. Locally modified or unmanaged
// directories are preserved unless force is true.
func Install(skill Skill, target Target, force bool) (ActionResult, error) {
	if !validSkillNameRe.MatchString(skill.Name) {
		return ActionResult{}, fmt.Errorf("invalid skill name %q", skill.Name)
	}
	skillDir := filepath.Join(target.Dir, skill.Name)
	res := ActionResult{
		Skill:  skill.Name,
		Target: target,
		Path:   skillDir,
	}

	state, err := Inspect(skill, target)
	if err != nil {
		return res, err
	}
	if state == StateInstalled && !force {
		res.Outcome = "up_to_date"
		return res, nil
	}
	if state == StateModified && !force {
		res.Outcome = "skipped_modified"
		res.Reason = "locally modified or unmanaged directory; pass --force to overwrite"
		return res, nil
	}

	if info, lerr := os.Lstat(skillDir); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return res, fmt.Errorf("refusing to write through symlink %s", skillDir)
	}

	oldManifest, _ := readManifest(skillDir)

	bundledSums, contents, err := bundledFileChecksums(skill)
	if err != nil {
		return res, err
	}

	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return res, fmt.Errorf("create skill directory %s: %w", skillDir, err)
	}

	// Remove files that belonged to an older GBX manifest and are no longer bundled,
	// without touching any user-added extra files.
	if oldManifest != nil {
		for oldRel := range oldManifest.Files {
			if _, stillPresent := bundledSums[oldRel]; !stillPresent {
				if isSafeRelPath(oldRel) {
					oldPath := filepath.Join(skillDir, filepath.FromSlash(oldRel))
					if info, err := os.Lstat(oldPath); err == nil && info.Mode()&os.ModeSymlink == 0 && !info.IsDir() {
						_ = os.Remove(oldPath)
					}
				}
			}
		}
	}

	for _, rel := range skill.Files {
		if !isSafeRelPath(rel) {
			return res, fmt.Errorf("unsafe embedded path %q", rel)
		}
		dest := filepath.Join(skillDir, filepath.FromSlash(rel))
		if err := ensureNoSymlinkSubpath(skillDir, rel); err != nil {
			return res, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return res, fmt.Errorf("create directory for %s: %w", dest, err)
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(rel, "scripts/") {
			mode = 0o755
		}
		if err := fsutil.WriteFileAtomic(dest, contents[rel], mode); err != nil {
			return res, fmt.Errorf("write %s: %w", dest, err)
		}
		res.FilesWritten++
	}

	manifestBytes, err := json.MarshalIndent(skillManifest{
		ManagedBy: managedByGBX,
		Name:      skill.Name,
		Files:     bundledSums,
	}, "", "  ")
	if err != nil {
		return res, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := fsutil.WriteFileAtomic(filepath.Join(skillDir, manifestFilename), manifestBytes, 0o644); err != nil {
		return res, fmt.Errorf("write skill manifest: %w", err)
	}

	if state == StateNotInstalled {
		res.Outcome = "installed"
	} else {
		res.Outcome = "updated"
	}
	return res, nil
}

// Remove deletes a GBX-managed skill directory from target. Unmanaged or locally
// modified skill directories are preserved unless force is true.
func Remove(skillName string, target Target, force bool) (ActionResult, error) {
	if !validSkillNameRe.MatchString(skillName) {
		return ActionResult{}, fmt.Errorf("invalid skill name %q", skillName)
	}
	skillDir := filepath.Join(target.Dir, skillName)
	res := ActionResult{
		Skill:  skillName,
		Target: target,
		Path:   skillDir,
	}

	info, err := os.Lstat(skillDir)
	if err != nil {
		if os.IsNotExist(err) {
			res.Outcome = "not_installed"
			return res, nil
		}
		return res, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return res, fmt.Errorf("refusing to remove symlink %s", skillDir)
	}

	manifest, err := readManifest(skillDir)
	if err != nil || manifest == nil || manifest.Name != skillName {
		if !force {
			res.Outcome = "skipped_unmanaged"
			res.Reason = "not managed by gbx; pass --force to remove"
			return res, nil
		}
	} else if !force {
		for rel, expectedSum := range manifest.Files {
			fp := filepath.Join(skillDir, filepath.FromSlash(rel))
			gotSum, err := sha256File(fp)
			if err != nil || gotSum != expectedSum {
				res.Outcome = "skipped_modified"
				res.Reason = "locally modified; pass --force to remove"
				return res, nil
			}
		}
	}

	if err := os.RemoveAll(skillDir); err != nil {
		return res, fmt.Errorf("remove %s: %w", skillDir, err)
	}
	res.Outcome = "removed"
	return res, nil
}

// DiscoverCustomSkills lists non-bundled skill directories present in target.Dir.
func DiscoverCustomSkills(target Target) ([]CustomSkill, error) {
	entries, err := os.ReadDir(target.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	cat, err := Catalog()
	if err != nil {
		return nil, err
	}
	bundledSet := make(map[string]bool, len(cat))
	for _, s := range cat {
		bundledSet[s.Name] = true
	}

	var custom []CustomSkill
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if bundledSet[ent.Name()] {
			continue
		}
		skillDir := filepath.Join(target.Dir, ent.Name())
		mdPath := filepath.Join(skillDir, "SKILL.md")
		data, err := os.ReadFile(mdPath)
		if err != nil {
			continue
		}
		name, desc := parseFrontmatter(string(data))
		if name == "" {
			name = ent.Name()
		}
		custom = append(custom, CustomSkill{
			Name:        name,
			Description: desc,
			Target:      target,
			Path:        skillDir,
		})
	}
	sort.Slice(custom, func(i, j int) bool { return custom[i].Name < custom[j].Name })
	return custom, nil
}

func isSafeRelPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	cleaned := path.Clean(rel)
	return cleaned == rel && cleaned != "." && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

func ensureNoSymlinkSubpath(baseDir, rel string) error {
	parts := strings.Split(rel, "/")
	cur := baseDir
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink inside skill directory: %s", cur)
		}
	}
	return nil
}

// parseFrontmatter extracts name and description from leading YAML frontmatter in SKILL.md.
func parseFrontmatter(content string) (name, description string) {
	trimmed := strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "---" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)
		switch key {
		case "name":
			name = val
		case "description":
			description = val
		}
	}
	return name, description
}
