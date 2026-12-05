package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/locale"
	"github.com/acpldev/gbx/internal/selfupdate"
	"github.com/spf13/cobra"
)

var (
	updateMethod        string
	runSelfUpdate       = selfupdate.SelfUpdate
	runUpdateCommand    = selfupdate.RunCommand
	defaultUpdateMethod = selfupdate.DefaultUpdateMethod
)

var updateCmd = func() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update gbx to the latest version",
		Long: `Update gbx to the latest release.

By default gbx downloads the prebuilt release archive for this platform,
verifies it against the release's SHA256SUMS, backs up the previous binary,
and replaces the executable in place (including binaries in GOPATH/bin).
Pass --method go to compile from source with go install instead.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUpdate(updateMethod)
		},
	}
	cmd.Flags().StringVar(&updateMethod, "method", "", "Update method: self (default, prebuilt binary) or go (compile via go install)")
	return cmd
}()

func runUpdate(method string) error {
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = defaultUpdateMethod()
	}
	if method != "self" && method != "go" {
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

	switch method {
	case "self":
		fmt.Println(locale.T("正在下载最新预编译二进制...", "Downloading latest gbx binary..."))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		backup, err := runSelfUpdate(ctx, latestVersion)
		if err != nil {
			if errors.Is(err, os.ErrPermission) && runtime.GOOS != "windows" {
				return fmt.Errorf("self-update failed (permission denied; try `sudo gbx update` or `curl -fsSL https://acpldev.github.io/install.sh | bash`): %w", err)
			}
			return fmt.Errorf("self-update failed (try --method go to build from source): %w", err)
		}
		if backup != "" {
			fmt.Printf("Previous version retained at: %s\n", backup)
		}
		fmt.Println("\n🎉 Successfully updated gbx to the latest version!")
	case "go":
		target := selfupdate.GoInstallTarget(latestVersion)
		fmt.Printf("Updating via Go... Running 'go install %s'\n", target)
		if err := runUpdateCommand("go", "install", target); err != nil {
			return fmt.Errorf("go update failed: %w", err)
		}
		fmt.Println("\n🎉 Successfully updated gbx to the latest version via Go!")
	}
	return nil
}

func init() {
	rootCmd.AddCommand(updateCmd)
}
