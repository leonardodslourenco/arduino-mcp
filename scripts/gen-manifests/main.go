package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/leonardodslourenco/arduino-mcp/internal/releasegen"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gen-manifests", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var cfg releasegen.Config
	fs.StringVar(&cfg.Version, "version", "", "Release SemVer (with or without leading v, required)")
	fs.StringVar(&cfg.Tag, "tag", "", "Release tag (defaults to v<version>)")
	fs.StringVar(&cfg.ChecksumsPath, "checksums", "", "Path to sha256sum checksums.txt file (required)")
	fs.StringVar(&cfg.OutDir, "out", "", "Output directory for generated manifests (required)")
	fs.StringVar(&cfg.Repo, "repo", releasegen.DefaultRepo, "GitHub repository owner/name")
	fs.StringVar(&cfg.WingetID, "winget-id", releasegen.DefaultWingetID, "Winget PackageIdentifier")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "gen-manifests: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}

	files, err := releasegen.Generate(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "gen-manifests: %v\n", err)
		return 1
	}

	for _, f := range files {
		if _, err := fmt.Fprintln(stdout, f); err != nil {
			fmt.Fprintf(stderr, "gen-manifests: write stdout: %v\n", err)
			return 1
		}
	}
	return 0
}
