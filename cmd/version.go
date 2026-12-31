package cmd

import (
	"fmt"
	"strings"

	"github.com/acpldev/gbx/internal/grokbundle"
	"github.com/acpldev/gbx/internal/groklaunch"
	"github.com/spf13/cobra"
)

// Version is set dynamically via ldflags during build.
var Version = "dev"

// versionText reports gbx and the gbx-runtime-gb it runs. Release builds pin an
// open-source gbx-runtime-gb; other builds name the external binary they would use.
// It never downloads anything.
func versionText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "gbx version %s\n", Version)
	if grokbundle.Available() {
		fmt.Fprintf(&b, "gbx-runtime-gb version %s\n", grokbundle.RuntimeVersion())
		return b.String()
	}
	b.WriteString("gbx-runtime-gb not pinned by this build")
	if path, err := groklaunch.LookSystemPath(); err == nil {
		fmt.Fprintf(&b, "; using %s", path)
	}
	b.WriteString("\n")
	return b.String()
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the gbx and pinned gbx-runtime-gb versions",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Print(versionText())
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)

	// Setting Version makes cobra handle --version itself. Without it the flag
	// is unknown, and because FParseErrWhitelist.UnknownFlags is enabled it
	// would be dropped silently and the root RunE would launch a session.
	rootCmd.Version = Version
	rootCmd.SetVersionTemplate("{{gbxVersionText}}")
	cobra.AddTemplateFunc("gbxVersionText", versionText)
}
