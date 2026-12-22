package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// collectCommandPaths returns the argument path from cmd to every non-hidden
// command in its subtree, including cmd itself.
func collectCommandPaths(cmd *cobra.Command, prefix []string) [][]string {
	paths := [][]string{append([]string(nil), prefix...)}
	for _, sub := range cmd.Commands() {
		if sub.Hidden {
			continue
		}
		paths = append(paths, collectCommandPaths(sub, append(prefix, sub.Name()))...)
	}
	return paths
}

func TestAllCommandsFlagsAndHelp(t *testing.T) {
	paths := collectCommandPaths(rootCmd, nil)
	if len(paths) < 2 {
		t.Fatalf("expected subcommands under rootCmd, found %d command(s)", len(paths))
	}

	for _, path := range paths {
		name := "root"
		if len(path) > 0 {
			name = strings.Join(path, "_")
		}

		t.Run(name, func(t *testing.T) {
			defer func() {
				rootCmd.SetArgs(nil)
				rootCmd.SetOut(nil)
				rootCmd.SetErr(nil)
				if r := recover(); r != nil {
					t.Fatalf("command %q panicked while building flags/help: %v", name, r)
				}
			}()

			// Locate target command and exercise flag merging explicitly.
			target, _, err := rootCmd.Find(path)
			if err != nil {
				t.Fatalf("find command %v: %v", path, err)
			}
			defer func() {
				if hf := target.Flags().Lookup("help"); hf != nil {
					_ = hf.Value.Set("false")
					hf.Changed = false
				}
			}()
			_ = target.InheritedFlags()
			_ = target.Flags()

			var outBuf, errBuf bytes.Buffer
			rootCmd.SetOut(&outBuf)
			rootCmd.SetErr(&errBuf)
			args := append(append([]string(nil), path...), "--help")
			rootCmd.SetArgs(args)

			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("execute %v: %v (stderr: %s)", args, err, errBuf.String())
			}

			helpOut := outBuf.String()
			if !strings.Contains(helpOut, "Usage:") {
				t.Errorf("help output for %v missing Usage section:\n%s", args, helpOut)
			}
		})
	}
}

func TestCAInitAndCertGeneration(t *testing.T) {
	tmpDir := t.TempDir()

	origCAOut, origCADays := caOutputDir, caValidDays
	origCertCA, origCertName, origCertOut, origCertDays, origCertHosts := certCADir, certName, certOutputDir, certValidDays, certHosts
	t.Cleanup(func() {
		caOutputDir, caValidDays = origCAOut, origCADays
		certCADir, certName, certOutputDir, certValidDays, certHosts = origCertCA, origCertName, origCertOut, origCertDays, origCertHosts
		for _, c := range []*cobra.Command{caInitCmd, certServerCmd, certAgentCmd} {
			c.Flags().VisitAll(func(f *pflag.Flag) {
				f.Changed = false
			})
		}
	})

	run := func(args ...string) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		rootCmd.SetOut(&outBuf)
		rootCmd.SetErr(&errBuf)
		rootCmd.SetArgs(args)
		defer func() {
			rootCmd.SetArgs(nil)
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
		}()
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("execute %v failed: %v (stderr: %s)", args, err, errBuf.String())
		}
	}

	run("ca", "init", "--output-dir", tmpDir, "--valid-days", "30")
	run("cert", "server", "--ca-dir", tmpDir, "--name", "server", "--out", tmpDir, "--hosts", "127.0.0.1,localhost", "--valid-days", "30")
	run("cert", "agent", "--ca-dir", tmpDir, "--name", "agent1", "--out", tmpDir, "--valid-days", "30")

	for _, f := range []string{"ca.crt", "ca.key", "server.crt", "server.key", "agent1.crt", "agent1.key"} {
		path := filepath.Join(tmpDir, f)
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("expected generated file %s: %v", f, err)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("generated file %s is empty", f)
		}
	}
}
