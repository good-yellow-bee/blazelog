// Package scripts_test runs the shell scripts, Makefile targets and release steps against stand-ins.
package scripts_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		return
	}
	os.Exit(m.Run())
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func run(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func withPath(dir string) string {
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// A release tag moves the image tag latest, a pre-release tag does not.
func TestReleaseImageTags(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID   string            `yaml:"id"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(read(t, "../.github/workflows/release.yml")), &workflow); err != nil {
		t.Fatal(err)
	}

	for ref, latest := range map[string]bool{"v1.2.3": true, "v1.2.3-rc.1": false} {
		output := filepath.Join(t.TempDir(), "output")
		var pushed []string
		for _, step := range workflow.Jobs["docker-push"].Steps {
			if step.ID == "version" {
				if out, err := run(".", []string{"GITHUB_REF_NAME=" + ref, "GITHUB_OUTPUT=" + output}, "bash", "-euc", step.Run); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			if tags := step.With["tags"]; tags != "" {
				for _, line := range strings.Split(read(t, output), "\n") {
					if key, value, ok := strings.Cut(line, "="); ok {
						tags = strings.ReplaceAll(tags, "${{ steps.version.outputs."+key+" }}", value)
					}
				}
				pushed = append(pushed, strings.Fields(strings.NewReplacer("${{ env.IMAGE_SERVER }}", "server", "${{ env.IMAGE_AGENT }}", "agent").Replace(tags))...)
			}
		}
		all := " " + strings.Join(pushed, " ") + " "
		for _, image := range []string{"server", "agent"} {
			if !strings.Contains(all, " "+image+":"+ref[1:]+" ") {
				t.Errorf("%s: %s is not pushed with its version:%s", ref, image, all)
			}
			if got := strings.Contains(all, " "+image+":latest "); got != latest {
				t.Errorf("%s: %s:latest pushed = %v, want %v", ref, image, got, latest)
			}
		}
		if strings.Contains(all, "${{") {
			t.Errorf("%s: unresolved tag:%s", ref, all)
		}
	}
}

// An interrupted "setup.sh --agent" can be run again.
func TestSetupAgentInterrupted(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
	write(t, filepath.Join(dir, "certs", "ca", "ca.crt"), "ca")
	// docker runs the script of the server image here, in certs/, with stand-ins for its programs.
	write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
for script; do :; done
for arg; do case $arg in AGENT=*|OWNER=*) export "$arg" ;; esac; done
cd certs && sh -euc "$(printf '%s' "$script" | sed 's|/blazelog |blazelog-stub |g')"
`)
	write(t, filepath.Join(dir, "bin", "chown"), "#!/bin/sh\n")
	write(t, filepath.Join(dir, "bin", "blazelog-stub"), `#!/bin/sh
while [ $# -gt 0 ]; do
    case $1 in --name) name=$2 ;; --out) out=$2 ;; esac
    shift
done
mkdir -p "$out" && echo cert > "$out/$name.crt"
[ -z "${INTERRUPT:-}" ] || exit 130
echo key > "$out/$name.key"
`)
	path := withPath(filepath.Join(dir, "bin"))

	if out, err := run(dir, []string{path, "INTERRUPT=1"}, "bash", "setup.sh", "--agent", "web1"); err == nil {
		t.Fatalf("the interrupted run succeeded: %s", out)
	}
	left, err := os.ReadDir(filepath.Join(dir, "certs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Errorf("certs/ holds %v after the interrupted run, want only ca", left)
	}
	if out, err := run(dir, []string{path}, "bash", "setup.sh", "--agent", "web1"); err != nil {
		t.Fatalf("second run: %v: %s", err, out)
	}
	for _, file := range []string{"agent.crt", "agent.key", "ca.crt"} {
		read(t, filepath.Join(dir, "certs", "web1", file))
	}
}

// A first install adds the password of the first admin, also to an .env written by hand.
func TestSetupAddsAdminPassword(t *testing.T) {
	for name, installed := range map[string]bool{"first install": false, "installed": true} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		write(t, filepath.Join(dir, ".env"), "BLAZELOG_HTTP_PORT=8081\n")
		if err := os.MkdirAll(filepath.Join(dir, "certs/server"), 0700); err != nil {
			t.Fatal(err)
		}
		if installed {
			write(t, filepath.Join(dir, "certs", "ca", "ca.key"), "key")
		}
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") echo /data/blazelog.db ;;
"volume inspect") echo "no such volume" >&2; exit 1 ;;
esac
`)
		out, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
		if (err != nil) != installed {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		added := strings.Contains(read(t, filepath.Join(dir, ".env")), "\nBLAZELOG_BOOTSTRAP_ADMIN_PASSWORD=")
		if added == installed || strings.Contains(out, "sign in as admin") == installed {
			t.Errorf("%s: password added = %v, output:\n%s", name, added, out)
		}
	}
}

// setup.sh refuses to generate a replacement BLAZELOG_DB_KEY when the data volume already has a database,
// fails closed if the volume probe errors, and does not probe when the volume does not exist.
func TestSetupRefusesMissingDBKeyWhenDBExists(t *testing.T) {
	t.Run("existing DB with missing key refused", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		write(t, filepath.Join(dir, ".env"), "BLAZELOG_MASTER_KEY=existing-master-key-32-bytes-long!!\n")
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") case "$*" in *db-path*) echo "${TEST_DB:-/data/blazelog.db}";; esac ;;
"volume inspect") echo '[{"Name":"blazelog-data"}]'; exit 0 ;;
"run --rm") echo exists; exit 0 ;;
esac
exit 0
`)
		out, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
		if err == nil {
			t.Fatalf("setup.sh succeeded with existing DB and missing BLAZELOG_DB_KEY:\n%s", out)
		}
		if !strings.Contains(out, "BLAZELOG_DB_KEY is missing") {
			t.Errorf("unexpected error output:\n%s", out)
		}
		if strings.Contains(read(t, filepath.Join(dir, ".env")), "BLAZELOG_DB_KEY=") {
			t.Error("setup.sh generated a replacement BLAZELOG_DB_KEY despite existing database")
		}
	})

	t.Run("probe error fails closed", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		write(t, filepath.Join(dir, ".env"), "BLAZELOG_MASTER_KEY=existing-master-key-32-bytes-long!!\n")
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") case "$*" in *db-path*) echo "${TEST_DB:-/data/blazelog.db}";; esac ;;
"volume inspect") echo '[{"Name":"blazelog-data"}]'; exit 0 ;;
"run --rm") echo "pull failed" >&2; exit 125 ;;
esac
exit 0
`)
		out, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
		if err == nil {
			t.Fatalf("setup.sh succeeded despite failed volume probe:\n%s", out)
		}
		if strings.Contains(read(t, filepath.Join(dir, ".env")), "BLAZELOG_DB_KEY=") {
			t.Error("setup.sh modified .env after probe failure")
		}
	})

	t.Run("missing volume outputs no such volume exit 1 and skips probe", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		log := filepath.Join(dir, "docker.log")
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
echo "$*" >> `+log+`
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") case "$*" in *db-path*) echo "${TEST_DB:-/data/blazelog.db}";; esac ;;
"volume inspect") echo "Error response from daemon: get blazelog-data: no such volume" >&2; exit 1 ;;
"run --rm") echo "unexpected docker run" >&2; exit 99 ;;
esac
exit 0
`)
		out, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
		if err != nil {
			t.Fatalf("setup.sh failed on missing volume: %v\n%s", err, out)
		}
		if strings.Contains(read(t, log), "alpine:3.25") {
			t.Errorf("setup.sh unexpectedly probed missing volume:\n%s", read(t, log))
		}
	})

	t.Run("docker daemon error fails closed before writing .env", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") case "$*" in *db-path*) echo "${TEST_DB:-/data/blazelog.db}";; esac ;;
"volume inspect") echo "Cannot connect to the Docker daemon" >&2; exit 1 ;;
esac
exit 0
`)
		out, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
		if err == nil {
			t.Fatalf("setup.sh succeeded when docker daemon was unavailable:\n%s", out)
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(statErr) {
			t.Errorf("setup.sh wrote .env despite volume inspect error: %v", statErr)
		}
	})

	t.Run("custom database.path in server.yaml is passed to volume probe", func(t *testing.T) {
		cases := []struct {
			name string
			yaml string
			want string
		}{
			{"multiline flow", "database: {\n path: /data/multi.db\n}\n", "DB_PATH=/data/multi.db"},
			{"quoted keys", "'database':\n  'path': /data/quoted.db\n", "DB_PATH=/data/quoted.db"},
			{"embedded hash", "database:\n  path: /data/a#1.db\n", "DB_PATH=/data/a#1.db"},
			{"comment", "database: { # path: /data/comment.db\n path: /data/right.db }\n", "DB_PATH=/data/right.db"},
			{
				name: "block yaml",
				yaml: "database:\n  path: \"/data/custom.sqlite\" # custom location\n",
				want: "DB_PATH=/data/custom.sqlite",
			},
			{
				name: "inline yaml",
				yaml: "database: {path: '/data/inline.sqlite', other: true}\n",
				want: "DB_PATH=/data/inline.sqlite",
			},
			{
				name: "inline yaml without path falls back to default",
				yaml: "database: {other: true}\n",
				want: "DB_PATH=/data/blazelog.db",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
				write(t, filepath.Join(dir, "config", "server.yaml"), tc.yaml)
				write(t, filepath.Join(dir, "config", "agent.yaml"), "")
				write(t, filepath.Join(dir, ".env"), "BLAZELOG_MASTER_KEY=existing-master-key-32-bytes-long!!\n")
				log := filepath.Join(dir, "docker.log")
				write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
echo "$*" >> `+log+`
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") case "$*" in *db-path*) echo "${TEST_DB:-/data/blazelog.db}";; esac ;;
"volume inspect") echo '[{"Name":"blazelog-data"}]'; exit 0 ;;
"run --rm") echo exists; exit 0 ;;
esac
exit 0
`)
				var cfg struct{ Database struct{ Path string } }
				if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
					t.Fatal(err)
				}
				if cfg.Database.Path == "" {
					cfg.Database.Path = "/data/blazelog.db"
				}
				out, err := run(dir, []string{"TEST_DB=" + cfg.Database.Path, withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh")
				if err == nil {
					t.Fatalf("setup.sh succeeded despite existing DB at custom path:\n%s", out)
				}
				if !strings.Contains(read(t, log), tc.want) {
					t.Errorf("expected probe to receive %q, got:\n%s", tc.want, read(t, log))
				}
			})
		}
	})
}

func TestSetupRefusesOtherSecretInShell(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
	write(t, filepath.Join(dir, "config", "server.yaml"), "")
	write(t, filepath.Join(dir, "config", "agent.yaml"), "")
	// Resolves the key like Compose: the shell first, then the last line of .env.
	write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$*" in *"-f - "*) ;; *) touch called; exit 1 ;; esac
cat > /dev/null
echo "value: ${BLAZELOG_DB_KEY-$(sed -n 's/^BLAZELOG_DB_KEY=//p' .env | tail -n 1)}"
`)
	write(t, filepath.Join(dir, "bin", "grep"), "#!/bin/sh\necho \"$*\" >> arguments\nexec /usr/bin/grep \"$@\"\n")
	for content, refused := range map[string]bool{
		"": true, "BLAZELOG_DB_KEY=in-file\n": true, "BLAZELOG_DB_KEY=in-shell\nBLAZELOG_DB_KEY=in-file\n": true,
		"BLAZELOG_DB_KEY=in-shell\n": false,
	} {
		_ = os.Remove(filepath.Join(dir, "called"))
		write(t, filepath.Join(dir, ".env"), content)
		out, _ := run(dir, []string{withPath(filepath.Join(dir, "bin")), "BLAZELOG_DB_KEY=in-shell"}, "bash", "setup.sh")
		_, err := os.Stat(filepath.Join(dir, "called"))
		if strings.Contains(out, "unset BLAZELOG_DB_KEY") != refused || os.IsNotExist(err) != refused {
			t.Errorf(".env %q: %s", content, out)
		}
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "arguments")); strings.Contains(string(args), "in-shell") {
		t.Error("the key is an argument of a command")
	}
}

// Compose also reads "NAME = value". A second, random key must not end up in .env then.
func TestSetupKeepsKeyWrittenWithSpaces(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
	write(t, filepath.Join(dir, "config", "server.yaml"), "")
	write(t, filepath.Join(dir, "config", "agent.yaml"), "")
	write(t, filepath.Join(dir, ".env"), "BLAZELOG_DB_KEY = in-file\n")
	write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$*" in
*"-f - "*) case "$(cat)" in *"BLAZELOG_DB_KEY:+set"*) echo "- set" ;; *":+set"*) ;; *) echo same ;; esac ;;
"compose config"*) echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run"*) echo /data/blazelog.db ;;
"volume inspect"*) echo "no such volume" >&2; exit 1 ;;
esac
`)
	out, err := run(dir, []string{withPath(filepath.Join(dir, "bin")), "BLAZELOG_DB_KEY=in-file"}, "bash", "setup.sh")
	env := read(t, filepath.Join(dir, ".env"))
	if err != nil || strings.Count(env, "BLAZELOG_DB_KEY") != 1 || !strings.Contains(env, "BLAZELOG_JWT_SECRET=") {
		t.Fatalf("%v: %s\n%s", err, out, env)
	}
	out, _ = run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh", "--update")
	if strings.Contains(out, "BLAZELOG_DB_KEY is missing") {
		t.Fatalf("--update does not see the key: %s", out)
	}
}

// setup.sh keeps or adds a secret by the value Compose reads from .env, not by the look of its lines.
func TestSetupJudgesSecretsLikeCompose(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil || exec.CommandContext(t.Context(), docker, "compose", "version").Run() != nil {
		t.Skip("needs docker compose")
	}
	for name, tc := range map[string]struct {
		env  string
		kept bool
	}{
		"quoted, starts with a space": {`CLICKHOUSE_PASSWORD=" pass word"`, true},
		"spaces around the sign":      {"CLICKHOUSE_PASSWORD = pass", true},
		"last line has the value":     {"CLICKHOUSE_PASSWORD=\nexport CLICKHOUSE_PASSWORD=pass", true},
		"last line is empty":          {"CLICKHOUSE_PASSWORD=pass\nCLICKHOUSE_PASSWORD=", false},
		"empty quotes":                {`CLICKHOUSE_PASSWORD=""`, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
			write(t, filepath.Join(dir, "config", "server.yaml"), "")
			write(t, filepath.Join(dir, "config", "agent.yaml"), "")
			write(t, filepath.Join(dir, ".env"), "BLAZELOG_DB_KEY=x\nBLAZELOG_MASTER_KEY=x\nBLAZELOG_JWT_SECRET=x\nBLAZELOG_CSRF_SECRET=x\n"+tc.env+"\n")
			write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$*" in
*"-f - "*) exec `+docker+` "$@" ;;
"compose config"*) echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run"*) echo /data/blazelog.db ;;
"volume inspect"*) echo "no such volume" >&2; exit 1 ;;
esac
`)
			env := []string{withPath(filepath.Join(dir, "bin"))}
			if out, _ := run(dir, env, "bash", "setup.sh", "--update"); strings.Contains(out, "CLICKHOUSE_PASSWORD is missing") == tc.kept {
				t.Errorf("--update: %s", out)
			}
			if out, err := run(dir, env, "bash", "setup.sh", "--install"); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			added := strings.Count(read(t, filepath.Join(dir, ".env")), "CLICKHOUSE_PASSWORD") > strings.Count(tc.env, "CLICKHOUSE_PASSWORD")
			if added == tc.kept {
				t.Errorf("new password added = %v", added)
			}
		})
	}
}

func TestSetupExistingModesNeverInitialize(t *testing.T) {
	for _, mode := range []string{"--restore", "--update"} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
		write(t, filepath.Join(dir, "config", "server.yaml"), "")
		write(t, filepath.Join(dir, "config", "agent.yaml"), "")
		write(t, filepath.Join(dir, "bin", "docker"), `#!/bin/sh
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"compose config") echo '{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"}}}' ;;
"compose run") echo /data/blazelog.db ;;
"volume inspect") echo "no such volume" >&2; exit 1 ;;
esac
`)
		if _, err := run(dir, []string{withPath(filepath.Join(dir, "bin"))}, "bash", "setup.sh", mode); err == nil {
			t.Fatal("missing keys accepted")
		}
		if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) {
			t.Fatal("unexpected .env")
		}
	}
}

// A first start that stopped before the agent was registered can be continued with --update.
func TestLocalStartNeedsOnlyTheKeyOfARegisteredAgent(t *testing.T) {
	for agents, refused := range map[string]bool{"No agents": false, "id-1  dev  (created 2026-12-27 10:00)": true, "id-1  dev-west  (created 2026-12-27 10:00)\n    project id-2  dev": false} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "scripts", "start.sh"), read(t, "blazelog-start.sh"))
		write(t, filepath.Join(dir, "configs", "server-local.yaml"), "")
		write(t, filepath.Join(dir, "configs", "agent-local.yaml"), "")
		write(t, filepath.Join(dir, "build", "blazelog"), "#!/bin/sh\necho '"+agents+"'\n")
		// The server ends at once, so the script stops there at the latest.
		write(t, filepath.Join(dir, "build", "blazelog-server"), "#!/bin/sh\n")
		write(t, filepath.Join(dir, "bin", "sleep"), "#!/bin/sh\n")
		out, _ := run(dir, []string{withPath(filepath.Join(dir, "bin")), "BLAZELOG_MASTER_KEY=x", "BLAZELOG_DB_KEY=x", "BLAZELOG_JWT_SECRET=x", "BLAZELOG_CSRF_SECRET=x", "CLICKHOUSE_PASSWORD=x"},
			"bash", "scripts/start.sh", "--update")
		if strings.Contains(out, "Restore data/agent-key") != refused || strings.Contains(out, "Starting server") == refused {
			t.Errorf("with %q registered: %s", agents, out)
		}
	}
}

// The backup commands of the guide archive the volumes of the project in use.
func TestBackupCommandsUseProjectName(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	write(t, filepath.Join(dir, "installation.sh"), read(t, "../deployments/docker/installation.sh"))
	write(t, filepath.Join(dir, "docker"), `#!/bin/sh
echo "$1 $2 $3" >> `+log+`-calls
case "$1 $2" in
"compose -f"|"compose --env-file") cat > /dev/null ;;
"image inspect") [ -z "$NO_IMAGE" ] ;;
"compose config") echo '{"name":"shop","services":{"server":{"image":"test","environment":{"BLAZELOG_MASTER_KEY":"test-master","BLAZELOG_DB_KEY":"test-$$db"}}},"volumes":{"data":{"name":"'"${DATA:-shop-data}"'"},"clickhouse-data":{"name":"shop-clickhouse-data"}}}' ;;
"run --rm") echo "$*" >> `+log+`; echo "$BLAZELOG_DB_KEY" > `+log+`-key ;;
esac
`)
	env := []string{withPath(dir), "BLAZELOG_BACKUP_KEY=test-archive"}
	if out, err := run(dir, env, "bash", "installation.sh", "backup", t.TempDir(), "1", "1", "1"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	args := read(t, log)
	if key := read(t, log+"-key"); key != "test-$db\n" { // docker compose config doubles each $
		t.Errorf("wrong database key %q", key)
	}
	for _, bad := range []struct{ name, archive, data, message string }{
		{"relative archive", "archive", "", "absolute path"},
		{"other volume", t.TempDir(), "elsewhere", "standard Compose volumes"},
	} {
		out, err := run(dir, append(env, "DATA="+bad.data), "/bin/bash", "installation.sh", "backup", bad.archive, "1", "1", "1")
		if err == nil || !strings.Contains(out, bad.message) || read(t, log) != args {
			t.Errorf("%s: %v: %s", bad.name, err, out)
		}
	}
	for _, binding := range []string{"shop-data:/sqlite:ro", "shop-clickhouse-data:/var/lib/clickhouse:ro", "/certs:ro", "--network none"} {
		if !strings.Contains(args, binding) {
			t.Errorf("missing %s", binding)
		}
	}
	for _, secret := range []string{"test-master", "test-db", "test-archive"} {
		if strings.Contains(args, secret) {
			t.Error("secret in arguments")
		}
	}
	if _, err := run(dir, env, "bash", "installation.sh", "restore", t.TempDir(), "1", "1", "1"); err == nil {
		t.Fatal("existing project accepted")
	}
	if read(t, log) != args {
		t.Fatal("mounted existing project during restore")
	}
	if !strings.Contains(args, "--pull never") {
		t.Error("may run an image from a registry")
	}
	write(t, log+"-calls", "")
	if _, err := run(dir, append(env, "NO_IMAGE=1"), "bash", "installation.sh", "restore", t.TempDir(), "1", "1", "1"); err == nil {
		t.Fatal("missing image accepted")
	}
	if calls := read(t, log+"-calls"); strings.Contains(calls, "volume create") || strings.Contains(calls, "run --rm") {
		t.Errorf("continued without the image: %s", calls)
	}
}

func TestSmokeServerRemovesItsFolder(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "server"), `#!/bin/sh
if [ "$1" = init-db ]; then exit 0; elif [ "$1" = health ]; then [ -s "$STATE/folder" ]; else pwd > "$STATE/folder"; exec sleep 30 >/dev/null 2>&1; fi
`)
	if out, err := run(".", []string{"STATE=" + dir}, "./smoke-server.sh", filepath.Join(dir, "server")); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	folder := strings.TrimSpace(read(t, filepath.Join(dir, "folder")))
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("%s is left behind (%v)", folder, err)
		os.RemoveAll(folder)
	}
}

func TestLoadTestNeedsPassword(t *testing.T) {
	bin := t.TempDir()
	write(t, filepath.Join(bin, "curl"), "#!/bin/sh\necho 200\n")
	write(t, filepath.Join(bin, "k6"), "#!/bin/sh\necho k6 ran\n")
	out, err := run(".", []string{withPath(bin), "BLAZELOG_PASS="}, "./load-test.sh", "--k6-only")
	if err == nil || !strings.Contains(out, "BLAZELOG_PASS") || strings.Contains(out, "k6 ran") {
		t.Errorf("without a password: err = %v, output:\n%s", err, out)
	}
}

// Without a password k6 is not run, the Go benchmarks are.
func TestLoadTestRunsBenchmarksWithoutPassword(t *testing.T) {
	bin := t.TempDir()
	write(t, filepath.Join(bin, "curl"), "#!/bin/sh\necho 200\n")
	write(t, filepath.Join(bin, "k6"), "#!/bin/sh\necho k6 ran\n")
	write(t, filepath.Join(bin, "go"), "#!/bin/sh\necho benchmarks ran\n")
	// The real tee would overwrite saved results in /tmp.
	write(t, filepath.Join(bin, "tee"), "#!/bin/sh\ncat\n")
	out, err := run(".", []string{withPath(bin), "BLAZELOG_PASS="}, "./load-test.sh", "--all")
	if err == nil || !strings.Contains(out, "BLAZELOG_PASS") || !strings.Contains(out, "benchmarks ran") || strings.Contains(out, "k6 ran") {
		t.Errorf("err = %v, output:\n%s", err, out)
	}
}

// A k6 script run by itself stops without a password. Node runs the start of the
// script, so no k6 and no server are needed.
func TestK6ScriptsNeedPassword(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join("k6", "*.js"))
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no k6 scripts: %v", err)
	}
	// CI must run it, a developer without node may not.
	if _, err := exec.LookPath("node"); err != nil && os.Getenv("CI") == "" {
		t.Skip("node is not installed: the k6 scripts are not checked")
	}
	const start = `const source = require('fs').readFileSync(process.argv[1], 'utf8')
		.replace(/^import .*$/gm, '').replace(/^export default /gm, 'const main = ').replace(/^export /gm, '');
	new Function('__ENV', source)({});`
	for _, script := range scripts {
		out, err := run(".", nil, "node", "-e", start, script)
		if err == nil || !strings.Contains(out, "set BLAZELOG_PASS") {
			t.Errorf("%s: err = %v, output:\n%s", script, err, out)
		}
	}
}

func TestInstallSystemdKeepsConfigs(t *testing.T) {
	for name, exists := range map[string]bool{"first install": false, "configs present": true} {
		dir := t.TempDir()
		log := filepath.Join(dir, "log")
		status := "1"
		if exists {
			status = "0"
		}
		// Nothing runs as root: sudo only notes what it was asked to do.
		write(t, filepath.Join(dir, "sudo"), "#!/bin/sh\necho \"$*\" >> "+log+"\n[ \"$1\" != test ] || exit "+status+"\n")
		if out, err := run("..", []string{withPath(dir)}, "make", "install-systemd"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for _, config := range []string{"configs/server.yaml", "configs/agent.yaml"} {
			if copied := strings.Contains(read(t, log), "cp "+config); copied == exists {
				t.Errorf("%s: %s copied = %v", name, config, copied)
			}
		}
	}
}

// generate-check installs its tools before it deletes the committed proto files.
func TestGenerateCheckKeepsProtoFilesWithoutTools(t *testing.T) {
	dir := t.TempDir()
	for _, file := range []string{"Makefile", "tools.mk", "go.mod"} {
		write(t, filepath.Join(dir, file), read(t, filepath.Join("..", file)))
	}
	generated := filepath.Join(dir, "internal", "proto", "blazelog", "v1", "log.pb.go")
	write(t, generated, "package v1\n")

	if out, err := run(dir, nil, "make", "generate-check", "GOCMD=false", "TOOLS_DIR="+filepath.Join(dir, "tools")); err == nil {
		t.Fatalf("succeeded without tools: %s", out)
	}
	read(t, generated)
}

func TestMakeHelp(t *testing.T) {
	out, err := run("..", nil, "make", "help")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if strings.Contains(out, "Makefile:") || !strings.Contains(out, "build-agent: Build the agent binary") {
		t.Errorf("help:\n%s", out)
	}
}

// A failed benchmark or k6 run fails the script, and the others still run.
func TestLoadTestReportsFailedRuns(t *testing.T) {
	for _, failing := range []string{"go", "k6", ""} {
		bin := t.TempDir()
		write(t, filepath.Join(bin, "curl"), "#!/bin/sh\necho 200\n")
		write(t, filepath.Join(bin, "go"), "#!/bin/sh\necho go ran\n")
		write(t, filepath.Join(bin, "k6"), "#!/bin/sh\necho k6 ran\n")
		if failing != "" {
			write(t, filepath.Join(bin, failing), "#!/bin/sh\necho "+failing+" ran\nexit 1\n")
		}
		// The real tee would overwrite saved results in /tmp.
		write(t, filepath.Join(bin, "tee"), "#!/bin/sh\ncat\n")
		out, err := run(".", []string{withPath(bin), "BLAZELOG_PASS=secret"}, "./load-test.sh", "--all")
		if (err != nil) != (failing != "") || strings.Count(out, "go ran") != 3 || strings.Count(out, "k6 ran") != 3 {
			t.Errorf("failing %q: err = %v, output:\n%s", failing, err, out)
		}
	}
}

func TestSetupRecoveryPreflight(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "setup.sh"), read(t, "../deployments/docker/setup.sh"))
	write(t, filepath.Join(dir, ".env"), "BLAZELOG_DB_KEY=fixture\nBLAZELOG_MASTER_KEY=fixture\nBLAZELOG_JWT_SECRET=fixture\nBLAZELOG_CSRF_SECRET=fixture\nCLICKHOUSE_PASSWORD=fixture\n")
	for _, file := range []string{"ca/ca.key", "ca/ca.crt", "server/server.key", "server/server.crt", "server/web.key", "server/web.crt", "server/ca.crt", "agent/agent.key", "agent/agent.crt", "agent/ca.crt", "agent/blazelog-key"} {
		write(t, filepath.Join(dir, "certs", file), "fixture")
	}
	write(t, filepath.Join(dir, "chown"), "#!/bin/sh\necho \"$*\" >> ../owners\n")
	write(t, filepath.Join(dir, "docker"), `#!/bin/bash
echo "$COMPOSE_FILE $*" >> calls
case "$1 $2" in
"compose -f") cat > /dev/null; echo "- set" ;;
"compose config") sed "s|ROOT|$PWD|g" model.json ;;
"compose run") case "$*" in
 *db-path*) echo /data/blazelog.db ;;
 *"chmod 600"*) cd certs && sh -euc "${!#}" ;;
 esac ;;
"volume inspect") echo exists ;;
"run --rm") case "$*" in
 *blazelog-clickhouse-data:*)
    code=${!#}
    MOUNT="$PWD/$LOG_STATE" DB_PATH="$PWD/absent" sh -euc "${code//\/var\/lib\/clickhouse/$PWD\/$LOG_STATE}" ;;
 *) echo exists ;;
 esac ;;
esac
`)
	model := `{"name":"blazelog","volumes":{"data":{"name":"blazelog-data"},"clickhouse-data":{"name":"blazelog-clickhouse-data"},"clickhouse-logs":{"name":"blazelog-clickhouse-logs"}},"networks":{"database":{"name":"blazelog-database","internal":true},"blazelog":{"name":"blazelog","internal":true}},"services":{"server":{"networks":{"blazelog":{},"database":null},"volumes":[{"type":"volume","source":"data","target":"/data"},{"type":"bind","source":"ROOT/certs/server","target":"/etc/blazelog/certs","read_only":true},{"type":"bind","source":"ROOT/config/server.yaml","target":"/etc/blazelog/server.yaml","read_only":true}]},"clickhouse":{"networks":{"database":null},"volumes":[{"type":"volume","source":"clickhouse-data","target":"/var/lib/clickhouse"},{"type":"volume","source":"clickhouse-logs","target":"/var/log/clickhouse-server"}]}}}`
	for _, file := range []string{"server.yaml", "agent.yaml"} {
		write(t, filepath.Join(dir, "config", file), "")
		if err := os.Chmod(filepath.Join(dir, "config", file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(model, "/config/server.yaml", "/other/config.yaml", 1),
		strings.Replace(model, "/certs/server", "/other/certs", 1),
		strings.Replace(model, `"clickhouse":{`, `"clickhouse":{"depends_on":{"proxy":{}},`, 1),
		strings.Replace(model, `"server":{`, `"server":{"depends_on":{"proxy":{}},`, 1),
		strings.Replace(model, `"clickhouse":{`, `"clickhouse":{"ports":[{"published":"8123"}],`, 1),
		strings.Replace(model, `"database":null`, `"database":null,"outside":null`, 1),
		strings.Replace(model, `"source":"clickhouse-data"`, `"source":"other"`, 1),
		strings.Replace(model, `"server":{`, `"server":{"network_mode":"host",`, 1),
	} {
		write(t, filepath.Join(dir, "calls"), "")
		write(t, filepath.Join(dir, "model.json"), bad)
		_, err := run(dir, []string{withPath(dir)}, "bash", filepath.Join(link, "setup.sh"), "--restore")
		if err == nil || strings.Contains(read(t, filepath.Join(dir, "calls")), "compose run") {
			t.Error("unsafe recovery configuration reached a container")
		}
	}
	write(t, filepath.Join(dir, "model.json"), model)
	for _, state := range []string{"empty", "missing", "directory", "clickhouse"} {
		root := filepath.Join(dir, state)
		if err := os.MkdirAll(filepath.Join(root, "store/abc"), 0700); err != nil {
			t.Fatal(err)
		}
		if state != "empty" {
			write(t, filepath.Join(root, "metadata/blazelog.sql"), "database")
			if err := os.Symlink("../store/abc", filepath.Join(root, "metadata/blazelog")); err != nil {
				t.Fatal(err)
			}
		}
		table := filepath.Join(root, "store/abc/logs.sql")
		if state == "directory" {
			if err := os.Mkdir(table, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if state == "clickhouse" {
			write(t, table, "table")
		}
		for _, mode := range []string{"--update", "--restore"} {
			write(t, filepath.Join(dir, "calls"), "")
			write(t, filepath.Join(dir, "owners"), "")
			out, err := run(dir, []string{withPath(dir), "LOG_STATE=" + state, "COMPOSE_FILE=base.yml:pin.yml", "COMPOSE_PATH_SEPARATOR=:"}, "bash", filepath.Join(link, "setup.sh"), mode)
			if (err == nil) != (state == "clickhouse") {
				t.Errorf("%s %s: %v %s", mode, state, err, out)
			}
			calls := read(t, filepath.Join(dir, "calls"))
			if mode == "--restore" && (strings.Contains(calls, "compose build") || !strings.HasPrefix(calls, "base.yml:pin.yml:restore-check.yml compose config")) {
				t.Error("expected isolated existing image and project")
			}
			if state == "clickhouse" {
				info, err := os.Stat(filepath.Join(dir, "certs/agent/blazelog-key"))
				if err != nil || info.Mode().Perm() != 0600 || !strings.Contains(read(t, filepath.Join(dir, "owners")), "1000 agent/blazelog-key") {
					t.Error("missing agent token permissions")
				}
			}
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "config/server.yaml")); err != nil || info.Mode().Perm() != 0644 {
		t.Error("the server cannot read its configuration")
	}
	env := []string{withPath(dir), "LOG_STATE=clickhouse"}
	write(t, filepath.Join(dir, ".env"), strings.Replace(read(t, filepath.Join(dir, ".env")), "BLAZELOG_CSRF_SECRET=fixture", "BLAZELOG_WEB_UI_ENABLED=false", 1))
	if out, err := run(dir, env, "bash", "setup.sh", "--update"); err != nil {
		t.Errorf("API without web UI: %v: %s", err, out)
	}
	if err := os.Remove(filepath.Join(dir, "certs/server/web.key")); err != nil {
		t.Fatal(err)
	}
	if out, err := run(dir, env, "bash", "setup.sh", "--update"); err == nil || !strings.Contains(out, "server/web.key") {
		t.Errorf("missing certificate key: %v: %s", err, out)
	}
}
