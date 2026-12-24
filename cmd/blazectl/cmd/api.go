package cmd

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/api/projects"
)

// apiTimeout outlasts a usual deletion of logs; a longer one may go on at the server.
const apiTimeout = 10 * time.Minute

var (
	apiServer   string
	apiUsername string
	apiCAFile   string
)

func addAPIFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&apiServer, "server", os.Getenv("BLAZELOG_SERVER"), "URL of the running server, such as https://logs.example.com (or BLAZELOG_SERVER)")
	cmd.Flags().StringVar(&apiUsername, "admin-user", os.Getenv("BLAZELOG_USERNAME"), "admin account on the server (or BLAZELOG_USERNAME); its password is asked for or read from BLAZELOG_PASSWORD")
	cmd.Flags().StringVar(&apiCAFile, "ca-file", "", "CA certificate that signed the server's certificate, when it is not a public one")
}

// apiClient talks to a running server as an admin.
type apiClient struct {
	base         string
	http         *http.Client
	accessToken  string
	refreshToken string
}

func loginFromFlags(ctx context.Context) (*apiClient, error) {
	if apiServer == "" || apiUsername == "" {
		return nil, errors.New("--server and --admin-user (or BLAZELOG_SERVER and BLAZELOG_USERNAME) are required: logs are deleted by the running server")
	}
	client, err := newAPIClient(apiServer, apiCAFile)
	if err != nil {
		return nil, err
	}
	password := os.Getenv("BLAZELOG_PASSWORD")
	if password == "" {
		if password, err = promptPassword(fmt.Sprintf("Password of %s: ", apiUsername)); err != nil {
			return nil, fmt.Errorf("read password: %w", err)
		}
	}
	if err := client.login(ctx, apiUsername, password); err != nil {
		return nil, err
	}
	return client, nil
}

func newAPIClient(server, caFile string) (*apiClient, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("server must be a URL such as https://logs.example.com, not %q", server)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("%s is not encrypted: use https, or http on this machine only", server)
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificate in %s", caFile)
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &apiClient{
		base: strings.TrimRight(server, "/") + "/api/v1",
		http: &http.Client{
			Transport: transport,
			Timeout:   apiTimeout,
			// A redirect could lead the password elsewhere, and turns a DELETE into a GET.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func (c *apiClient) login(ctx context.Context, username, password string) error {
	var resp auth.LoginResponse
	if err := c.do(ctx, http.MethodPost, "/auth/login", auth.LoginRequest{Username: username, Password: password}, &resp); err != nil {
		return fmt.Errorf("log in: %w", err)
	}
	c.accessToken, c.refreshToken = resp.AccessToken, resp.RefreshToken
	return nil
}

func (c *apiClient) logout(ctx context.Context) {
	if err := c.do(ctx, http.MethodPost, "/auth/logout", auth.LogoutRequest{RefreshToken: c.refreshToken}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: log out: %v\n", err)
	}
}

// project finds a project by name or ID (ID takes precedence).
func (c *apiClient) project(ctx context.Context, name, id string) (*projects.ProjectResponse, error) {
	var all []projects.ProjectResponse
	if err := c.do(ctx, http.MethodGet, "/projects", nil, &all); err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	for i := range all {
		if all[i].ID == id || (id == "" && all[i].Name == name) {
			return &all[i], nil
		}
	}
	if id != "" {
		name = id
	}
	return nil, fmt.Errorf("%w: %s", errProjectNotFound, name)
}

var errProjectNotFound = errors.New("project not found")

func projectPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID)
}

func (c *apiClient) countLogs(ctx context.Context, projectID string) (int64, error) {
	var resp projects.LogCountResponse
	err := c.do(ctx, http.MethodGet, projectPath(projectID)+"/logs/count", nil, &resp)
	return resp.Count, err
}

// eraseLogs deletes the entries of a project that contain text, or with confirm false only counts them.
func (c *apiClient) eraseLogs(ctx context.Context, projectID, text string, confirm bool) (*projects.EraseLogsResponse, error) {
	var resp projects.EraseLogsResponse
	err := c.do(ctx, http.MethodPost, projectPath(projectID)+"/logs/erase",
		projects.EraseLogsRequest{Text: text, Confirm: confirm}, &resp)
	if confirm {
		err = unconfirmed(err, "run the command again later to see what is left")
	}
	return &resp, err
}

// deleteProject deletes a project and its logs.
func (c *apiClient) deleteProject(ctx context.Context, projectID string) error {
	return unconfirmed(c.do(ctx, http.MethodDelete, projectPath(projectID), nil, nil),
		"run the command again later: \"project not found\" then means it was deleted")
}

// unconfirmed explains a failed deletion after which it is unknown what the server did:
// it was reached and gave no answer of its own, for example within apiTimeout.
func unconfirmed(err error, next string) error {
	var answer *apiError
	var network *net.OpError
	if err == nil || errors.As(err, &answer) && answer.message != "" ||
		errors.As(err, &network) && network.Op == "dial" {
		return err
	}
	return fmt.Errorf("the deletion is not confirmed, the server may still be running it: %s: %w", next, err)
}

// apiError is an answer of the server that reports a failure.
type apiError struct {
	status, code, message string
}

func (e *apiError) Error() string {
	if e.message == "" {
		return "server answered " + e.status
	}
	return fmt.Sprintf("server answered %s: %s", e.status, e.message)
}

func (c *apiClient) do(ctx context.Context, method, path string, body, out any) error {
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, &payload)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.accessToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failure struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&failure) != nil || failure.Error.Message == "" {
			return &apiError{status: resp.Status}
		}
		return &apiError{status: resp.Status, code: failure.Error.Code, message: failure.Error.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(&struct {
		Data any `json:"data"`
	}{out}); err != nil {
		return fmt.Errorf("read the server's answer: %w", err)
	}
	return nil
}
