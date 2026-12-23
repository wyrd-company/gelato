package main

import (
	"context"
	"os"
	"runtime/debug"

	"github.com/wyrd-company/gelato/cmd/soft/root"
	"github.com/wyrd-company/gelato/pkg/version"
)

var (
	// Version contains the application version number. It's set via ldflags
	// when building.
	Version = ""

	// CommitSHA contains the SHA of the commit that this application was built
	// against. It's set via ldflags when building.
	CommitSHA = ""

	// CommitDate contains the date of the commit that this application was
	// built against. It's set via ldflags when building.
	CommitDate = ""
)

func init() {
	if len(CommitSHA) >= 7 {
		vt := root.Command.VersionTemplate()
		root.Command.SetVersionTemplate(vt[:len(vt)-1] + " (" + CommitSHA[0:7] + ")\n")
	}
	if Version == "" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Sum != "" {
			Version = info.Main.Version
		} else {
			Version = "unknown (built from source)"
		}
	}
	root.Command.Version = Version

	version.Version = Version
	version.CommitSHA = CommitSHA
	version.CommitDate = CommitDate
}

func main() {
	if err := root.Command.ExecuteContext(context.Background()); err != nil {
		os.Exit(1)
	}
}
