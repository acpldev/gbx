package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/selfupdate"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

var updateMethod string

var updateCmd = func() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update gbx to the latest version",
		Long: `Update gbx to the latest release.

gbx detects how it was installed (go install or a downloaded binary)
and offers that method first. --method self|go skips the prompt, which
is required when stdin is not a terminal. The self method downloads the
release archive for this platform, checks it against the release's
SHA256SUMS, and keeps the previous binary as a backup.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUpdate(updateMethod)
		},
	}
	cmd.Flags().StringVar(&updateMethod, "method", "", "Update method: self or go (skips the prompt)")
	return cmd
}()

func runUpdate(method string) error {
	method = strings.ToLower(strings.TrimSpace(method))
	if method != "" && method != "self" && method != "go" {
		return fmt.Errorf("unknown update method %q; use self or go", method)
	}
	fmt.Printf("Current version: %s\n", Version)
	fmt.Println("Checking for updates...")

	latestVersion, checkErr := selfupdate.FetchLatestReleaseVersion()
	if checkErr != nil || latestVersion == "" {
		latestVersion = "unknown"
		if checkErr != nil {
			fmt.Printf("⚠️  Could not check for latest version (%v)\n", checkErr)
		} else {
			fmt.Println("⚠️  Could not check for latest version: the GitHub release endpoint did not answer")
		}
	} else {
		fmt.Printf("Latest version: %s\n\n", latestVersion)
	}
	if Version != "dev" && latestVersion != "unknown" && selfupdate.CanonicalReleaseTag(Version) == selfupdate.CanonicalReleaseTag(latestVersion) {
		fmt.Println("✨ You are already on the latest version!")
		return nil
	}

	detected := selfupdate.DetectInstallMethod()
	switch method {
	case "":
		if !term.IsTerminal(os.Stdin.Fd()) {
			return fmt.Errorf("no terminal to ask on; run gbx update --method %s (suggested) or self|go", detected)
		}
		method = promptUpdateMethod(detected)
	case "self", "go":
	default:
		return fmt.Errorf("unknown update method %q; use self or go", method)
	}

	switch method {
	case "self":
		fmt.Println("Downloading latest gbx binary...")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		backup, err := selfupdate.SelfUpdate(ctx, latestVersion)
		if err != nil {
			return fmt.Errorf("self-update failed (try the go method instead): %w", err)
		}
		if backup != "" {
			fmt.Printf("Previous version retained at: %s\n", backup)
		}
		fmt.Println("\n🎉 Successfully updated gbx to the latest version!")
	case "go":
		fmt.Println("Updating via Go... Running 'go install github.com/acpldev/gbx@latest'")
		if err := selfupdate.RunCommand("go", "install", "github.com/acpldev/gbx@latest"); err != nil {
			return fmt.Errorf("go update failed: %w", err)
		}
		fmt.Println("\n🎉 Successfully updated gbx to the latest version via Go!")
	case "manual":
		fmt.Println("\nPlease visit the following link to check alternative installation methods:")
		fmt.Println("🔗 https://github.com/acpldev/gbx#安装与编译")
	default:
		fmt.Println("Update cancelled.")
	}
	return nil
}

// updateChoice is one row of the update prompt; its number is its position.
type updateChoice struct{ method, text string }

// updateChoices lists the supported update methods.
func updateChoices() []updateChoice {
	return []updateChoice{
		{"self", "Auto update (download latest binary)"},
		{"go", "Update via Go (go install)"},
	}
}

// promptUpdateMethod asks which method to use; Enter picks the detected one.
func promptUpdateMethod(detected string) string {
	choices := updateChoices()
	labels := make(map[string]string, len(choices))
	fmt.Println(locale.T("选择更新方式:", "Choose update method:"))
	defaultChoice := choices[0].method
	for i, row := range choices {
		number := fmt.Sprintf("%d", i+1)
		labels[row.method] = number
		text := number + ". " + row.text
		if row.method == detected {
			text += "  ← detected"
			defaultChoice = detected
		}
		fmt.Println(text)
	}
	manual := len(choices) + 1
	cancel := len(choices) + 2
	fmt.Printf("%d. View installation instructions\n%d. Cancel\n", manual, cancel)
	fmt.Printf("Choose [1-%d] (Enter = %s): ", cancel, labels[defaultChoice])
	var choice string
	_, _ = fmt.Scanln(&choice)
	trimmed := strings.ToLower(strings.TrimSpace(choice))
	if trimmed == "" {
		return defaultChoice
	}
	for i, row := range choices {
		if trimmed == fmt.Sprintf("%d", i+1) || trimmed == row.method ||
			(row.method == "self" && trimmed == "auto") {
			return row.method
		}
	}
	switch trimmed {
	case fmt.Sprintf("%d", manual), "manual":
		return "manual"
	default:
		return "cancel"
	}
}

func init() {
	rootCmd.AddCommand(updateCmd)
}
