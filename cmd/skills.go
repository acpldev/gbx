package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/skills"
	"github.com/spf13/cobra"
)

type skillsFlagState struct {
	targets []string
	project bool
	dir     string
	force   bool
	all     bool
	asJSON  bool
}

var (
	skillsListFlags    skillsFlagState
	skillsInstallFlags skillsFlagState
	skillsRemoveFlags  skillsFlagState
	skillsPathFlags    skillsFlagState
)

var skillsCmd = &cobra.Command{
	Use:     "skills",
	Aliases: []string{"skill"},
	Short:   "Install and manage bundled platform Agent Skills (Android, iOS, macOS, Windows, Chrome)",
	Long: `Install, update, inspect, and remove GBX's modular platform Agent Skills.

Each skill combines the strongest native/official CLI for its platform with GBX's
core MCP tools — so you can mix Android CLI (layout, input, screen --annotate,
apksim), Xcode simctl/devicectl, macOS background AX, Windows UI Automation, and
Chrome CDP/Playwright without being locked into one rigid wrapper.

Default targets: grok (~/.grok/skills) and agents (~/.agents/skills).
Use --target codex, --target claude, --target all, --project, or --dir <path>
to choose other destinations. Local edits to installed skills are preserved
automatically unless --force is passed.

Examples:
  gbx skills                                # list bundled & custom skills
  gbx skills install                        # install/update all skills to grok + agents
  gbx skills install android chrome         # install only gbx-android and gbx-chrome
  gbx skills install --target all           # install to grok, agents, codex, and claude
  gbx skills install --project android      # install into ./.grok/skills and ./.agents/skills
  gbx skills remove android                 # remove gbx-android from default targets
  gbx skills show android                   # print gbx-android SKILL.md
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillsList(cmd.OutOrStdout(), skillsListFlags)
	},
}

var skillsListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List bundled GBX skills and their installation status",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillsList(cmd.OutOrStdout(), skillsListFlags)
	},
}

var skillsInstallCmd = &cobra.Command{
	Use:     "install [skill...]",
	Aliases: []string{"add", "sync"},
	Short:   "Install or update bundled skills (defaults to all skills)",
	Long: `Install or update bundled GBX skills into one or more agent skill directories.

Omit skill names (or pass "all") to install every bundled skill. Short aliases
are supported: android, ios, macos/mac, windows/win, chrome/web, local-coding.

Existing user modifications are never overwritten unless --force is specified.
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillsInstall(cmd.OutOrStdout(), args, skillsInstallFlags)
	},
}

var skillsRemoveCmd = &cobra.Command{
	Use:     "remove [skill...]",
	Aliases: []string{"rm", "uninstall"},
	Short:   "Remove GBX-managed skills from target directories",
	Long: `Remove installed GBX-managed skills from target directories.

Pass one or more skill names/aliases, or pass --all to remove all bundled skills.
Unmanaged or locally edited skills are preserved unless --force is specified.
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillsRemove(cmd.OutOrStdout(), args, skillsRemoveFlags)
	},
}

var skillsShowCmd = &cobra.Command{
	Use:     "show <skill>",
	Aliases: []string{"cat"},
	Short:   "Print the full SKILL.md content of a bundled skill",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		md, err := skills.ReadSkillMarkdown(args[0])
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.OutOrStdout(), md)
		return err
	},
}

var skillsPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Show resolved skill target directories",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runSkillsPath(cmd.OutOrStdout(), skillsPathFlags)
	},
}

func bindSkillTargetFlags(cmd *cobra.Command, state *skillsFlagState) {
	cmd.Flags().StringSliceVarP(&state.targets, "target", "t", nil,
		"Target skill directories: grok, agents, codex, claude, or all (default: grok,agents)")
	cmd.Flags().BoolVar(&state.project, "project", false,
		"Use project-local directories under the current working directory instead of $HOME")
	cmd.Flags().StringVar(&state.dir, "dir", "",
		"Use an explicit custom skills directory instead of --target/--project")
	cmd.Flags().BoolVar(&state.asJSON, "json", false, "Output machine-readable JSON")
}

func init() {
	bindSkillTargetFlags(skillsCmd, &skillsListFlags)
	bindSkillTargetFlags(skillsListCmd, &skillsListFlags)

	bindSkillTargetFlags(skillsInstallCmd, &skillsInstallFlags)
	skillsInstallCmd.Flags().BoolVarP(&skillsInstallFlags.force, "force", "f", false,
		"Overwrite locally modified or unmanaged skill directories")

	bindSkillTargetFlags(skillsRemoveCmd, &skillsRemoveFlags)
	skillsRemoveCmd.Flags().BoolVarP(&skillsRemoveFlags.force, "force", "f", false,
		"Remove even if locally modified or not managed by gbx")
	skillsRemoveCmd.Flags().BoolVar(&skillsRemoveFlags.all, "all", false,
		"Remove all bundled GBX skills from the selected targets")

	bindSkillTargetFlags(skillsPathCmd, &skillsPathFlags)

	skillsCmd.AddCommand(skillsListCmd, skillsInstallCmd, skillsRemoveCmd, skillsShowCmd, skillsPathCmd)
	rootCmd.AddCommand(skillsCmd)
}

type skillsListItem struct {
	skills.Skill
	States map[string]skills.InstallState `json:"states"`
}

type skillsListPayload struct {
	Targets []skills.Target      `json:"targets"`
	Bundled []skillsListItem     `json:"bundled"`
	Custom  []skills.CustomSkill `json:"custom,omitempty"`
}

func runSkillsList(out io.Writer, flags skillsFlagState) error {
	targets, err := skills.ResolveTargets(flags.targets, flags.project, flags.dir, "")
	if err != nil {
		return err
	}
	catalog, err := skills.Catalog()
	if err != nil {
		return err
	}

	items := make([]skillsListItem, 0, len(catalog))
	for _, s := range catalog {
		states := make(map[string]skills.InstallState, len(targets))
		for _, t := range targets {
			st, err := skills.Inspect(s, t)
			if err != nil {
				return err
			}
			states[t.Name] = st
		}
		items = append(items, skillsListItem{Skill: s, States: states})
	}

	var customs []skills.CustomSkill
	for _, t := range targets {
		found, err := skills.DiscoverCustomSkills(t)
		if err != nil {
			return err
		}
		customs = append(customs, found...)
	}

	if flags.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(skillsListPayload{
			Targets: targets,
			Bundled: items,
			Custom:  customs,
		})
	}

	fmt.Fprintln(out, locale.T("目标目录:", "Target directories:"))
	for _, t := range targets {
		fmt.Fprintf(out, "  %-8s %s\n", t.Name, t.Dir)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, locale.T("内置平台技能:", "Bundled skills:"))
	for _, item := range items {
		var statusParts []string
		for _, t := range targets {
			statusParts = append(statusParts, fmt.Sprintf("%s:%s", t.Name, formatInstallState(item.States[t.Name])))
		}
		aliasText := ""
		if len(item.Aliases) > 0 {
			aliasText = fmt.Sprintf(" (%s)", strings.Join(item.Aliases, "/"))
		}
		fmt.Fprintf(out, "  %-18s [%-7s] %s%s\n", item.Name, item.Category, strings.Join(statusParts, "  "), aliasText)
		if item.Description != "" {
			fmt.Fprintf(out, "    %s\n", item.Description)
		}
	}

	if len(customs) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, locale.T("已发现的自定义技能:", "Custom skills found:"))
		for _, c := range customs {
			fmt.Fprintf(out, "  %-18s [%s] %s\n", c.Name, c.Target.Name, c.Path)
			if c.Description != "" {
				fmt.Fprintf(out, "    %s\n", c.Description)
			}
		}
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, locale.T(
		"提示：运行 `gbx skills install` 一键安装全部，或 `gbx skills install android chrome` 按需安装；支持 `--target codex|claude|all` 与 `--project`。",
		"Tip: run `gbx skills install` to install all skills, or `gbx skills install android chrome` for a subset; use `--target codex|claude|all` or `--project`.",
	))
	return nil
}

func runSkillsInstall(out io.Writer, args []string, flags skillsFlagState) error {
	targets, err := skills.ResolveTargets(flags.targets, flags.project, flags.dir, "")
	if err != nil {
		return err
	}
	selected, err := skills.ResolveSelection(args)
	if err != nil {
		return err
	}

	var results []skills.ActionResult
	var installed, updated, upToDate, skipped int
	for _, t := range targets {
		for _, s := range selected {
			res, err := skills.Install(s, t, flags.force)
			if err != nil {
				return err
			}
			results = append(results, res)
			switch res.Outcome {
			case "installed":
				installed++
			case "updated":
				updated++
			case "up_to_date":
				upToDate++
			case "skipped_modified":
				skipped++
			}
		}
	}

	if flags.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"targets": targets,
			"results": results,
		})
	}

	for _, r := range results {
		fmt.Fprintf(out, "  %-18s -> %-8s %-14s %s\n", r.Skill, r.Target.Name, formatOutcomeLabel(r.Outcome), r.Path)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, locale.Tf(
		"完成：新安装 %d，已更新 %d，已是最新 %d，保留本地修改跳过 %d。",
		"Done: %d installed, %d updated, %d up to date, %d skipped (locally modified).",
		installed, updated, upToDate, skipped,
	))
	if skipped > 0 {
		fmt.Fprintln(out, locale.T(
			"提示：带本地修改的技能已自动跳过以防覆盖；如需恢复内置版本请附加 `--force`。",
			"Note: locally modified skills were skipped to preserve your edits; pass `--force` to overwrite.",
		))
	}
	return nil
}

func runSkillsRemove(out io.Writer, args []string, flags skillsFlagState) error {
	if !flags.all && len(args) == 0 {
		return errors.New(locale.T(
			"请指定要卸载的技能名称（如 `gbx skills remove android`），或传入 `--all` 卸载全部内置技能",
			"specify at least one skill name (e.g. `gbx skills remove android`) or pass `--all` to remove all bundled skills",
		))
	}
	targets, err := skills.ResolveTargets(flags.targets, flags.project, flags.dir, "")
	if err != nil {
		return err
	}

	var names []string
	if flags.all {
		cat, err := skills.Catalog()
		if err != nil {
			return err
		}
		for _, s := range cat {
			names = append(names, s.Name)
		}
	} else {
		seen := map[string]bool{}
		for _, raw := range args {
			for _, token := range strings.Split(raw, ",") {
				key := strings.TrimSpace(token)
				if key == "" {
					continue
				}
				if s, ok, err := skills.Lookup(key); err == nil && ok {
					key = s.Name
				}
				if !seen[key] {
					seen[key] = true
					names = append(names, key)
				}
			}
		}
	}

	var results []skills.ActionResult
	var removed, skipped, absent int
	for _, t := range targets {
		for _, name := range names {
			res, err := skills.Remove(name, t, flags.force)
			if err != nil {
				return err
			}
			results = append(results, res)
			switch res.Outcome {
			case "removed":
				removed++
			case "not_installed":
				absent++
			default:
				skipped++
			}
		}
	}

	if flags.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"targets": targets,
			"results": results,
		})
	}

	for _, r := range results {
		fmt.Fprintf(out, "  %-18s -> %-8s %-14s %s\n", r.Skill, r.Target.Name, formatOutcomeLabel(r.Outcome), r.Path)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, locale.Tf(
		"完成：已移除 %d，未安装 %d，保护跳过 %d。",
		"Done: %d removed, %d not installed, %d skipped.",
		removed, absent, skipped,
	))
	if skipped > 0 {
		fmt.Fprintln(out, locale.T(
			"提示：非 gbx 托管或已有本地修改的技能已保护跳过；如需强制删除请附加 `--force`。",
			"Note: unmanaged or locally modified skills were preserved; pass `--force` to remove them.",
		))
	}
	return nil
}

func runSkillsPath(out io.Writer, flags skillsFlagState) error {
	targets, err := skills.ResolveTargets(flags.targets, flags.project, flags.dir, "")
	if err != nil {
		return err
	}

	type pathEntry struct {
		skills.Target
		Exists bool `json:"exists"`
	}
	entries := make([]pathEntry, 0, len(targets))
	for _, t := range targets {
		_, statErr := os.Stat(t.Dir)
		entries = append(entries, pathEntry{
			Target: t,
			Exists: statErr == nil,
		})
	}

	if flags.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}

	for _, e := range entries {
		state := locale.T("不存在（安装时自动创建）", "missing (created on install)")
		if e.Exists {
			state = locale.T("已存在", "exists")
		}
		fmt.Fprintf(out, "%-8s  %s  (%s)\n", e.Name, e.Dir, state)
	}
	return nil
}

func formatInstallState(st skills.InstallState) string {
	switch st {
	case skills.StateInstalled:
		return locale.T("✓已安装", "✓installed")
	case skills.StateOutdated:
		return locale.T("↑可更新", "↑outdated")
	case skills.StateModified:
		return locale.T("✎已修改", "✎modified")
	default:
		return locale.T("·未安装", "·missing")
	}
}

func formatOutcomeLabel(outcome string) string {
	switch outcome {
	case "installed":
		return locale.T("✓ 已安装", "✓ installed")
	case "updated":
		return locale.T("↑ 已更新", "↑ updated")
	case "up_to_date":
		return locale.T("· 已是最新", "· up to date")
	case "skipped_modified":
		return locale.T("⚠ 跳过(已修改)", "⚠ skipped (modified)")
	case "skipped_unmanaged":
		return locale.T("⚠ 跳过(非托管)", "⚠ skipped (unmanaged)")
	case "removed":
		return locale.T("✓ 已移除", "✓ removed")
	case "not_installed":
		return locale.T("· 未安装", "· not installed")
	default:
		return outcome
	}
}
