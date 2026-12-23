package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// command runs a program and returns what it printed. Its messages are part of the error.
func command(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	var out, messages bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &messages
	if err := cmd.Run(); err != nil {
		text := strings.TrimSpace(messages.String())
		return out.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text[max(0, len(text)-2000):])
	}
	return out.String(), nil
}

// project is one Docker Compose project.
type project struct {
	name string
	dir  string
	env  []string
}

func (p *project) environ() []string {
	return append([]string{"COMPOSE_PROJECT_NAME=" + p.name}, p.env...)
}

func (p *project) compose(args ...string) (string, error) {
	return command(p.dir, p.environ(), "docker", append([]string{"compose"}, args...)...)
}

// sh runs a shell script in a running container of the project, with arguments $1, $2 and so on.
func (p *project) sh(service, script string, args ...string) (string, error) {
	return p.compose(append([]string{"exec", "-T", service, "sh", "-euc", script, "sh"}, args...)...)
}

// container returns the name Compose gives the only container of a service.
func (p *project) container(service string) string { return p.name + "-" + service + "-1" }

// copyOut writes the content of a file in a container from an offset on to a local file.
func (p *project) copyOut(service, path string, offset int64, to string) error {
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.CommandContext(context.Background(), "docker", "exec", p.container(service), "tail", "-c", fmt.Sprintf("+%d", offset+1), path) //nolint:gosec // arguments of the trial, no shell
	var messages bytes.Buffer
	cmd.Stdout, cmd.Stderr = f, &messages
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("copy %s: %w: %s", path, err, messages.String())
	}
	return f.Close()
}
