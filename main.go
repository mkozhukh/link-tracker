package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var (
	verbose     bool
	workers     int
	noExternal  bool
	timeout     int
	maxLinks    int
	exclude     []string
	binaryCheck string
	doubleCheck bool
	markdown    bool
	noProgress  bool
)

var rootCmd = &cobra.Command{
	Use:   "link-tracker [URL]",
	Short: "Check HTML links on a website",
	Long:  `A CLI tool that checks the correctness of HTML links on a domain within a specified subfolder.`,
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		startURL := args[0]

		checker := NewLinkChecker(startURL, workers, verbose, noExternal, timeout, maxLinks, exclude, binaryCheck, doubleCheck, markdown, noProgress)
		if err := checker.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	},
}

func init() {
	rootCmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Enable verbose output (disables progress bar)")
	rootCmd.Flags().IntVarP(&workers, "workers", "w", 10, "Number of concurrent workers")
	rootCmd.Flags().IntVar(&maxLinks, "max-links", 1000, "Maximum number of links to check")
	rootCmd.Flags().BoolVar(&noExternal, "no-external", false, "Ignore external links")
	rootCmd.Flags().BoolVar(&doubleCheck, "double-check", false, "Use GET for links that fail HEAD with 404")
	rootCmd.Flags().BoolVar(&markdown, "markdown", false, "Output results in markdown format")
	rootCmd.Flags().BoolVar(&noProgress, "no-progress", false, "Disable progress bar")
	rootCmd.Flags().IntVarP(&timeout, "timeout", "t", 5, "Request timeout in seconds")
	rootCmd.Flags().StringSliceVar(&exclude, "exclude", []string{}, "Exclude links starting with this string (can be used multiple times)")
	rootCmd.Flags().StringVar(&binaryCheck, "binary-check", "skip", "How to handle binary files when HEAD fails: 'skip' or 'error'")
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
