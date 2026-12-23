package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Key is where the agent finds the key it proves its identity with.
type Key struct {
	File  string // read at each call, so a corrected key needs no restart
	Value string // used without a File
}

// keyCredentials sends the key with every call.
type keyCredentials struct {
	key Key
	tls bool
}

func (c keyCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	key, err := c.key.read()
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}
	return map[string]string{"authorization": "Bearer " + key}, nil
}

// RequireTransportSecurity is false only if the configuration turns TLS off.
func (c keyCredentials) RequireTransportSecurity() bool { return c.tls }

func (k Key) read() (string, error) {
	key := k.Value
	if k.File != "" {
		data, err := os.ReadFile(k.File)
		if err != nil {
			return "", fmt.Errorf("read agent key: %w", err)
		}
		key = string(data)
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("the agent has no key: set agent.key_file or BLAZELOG_AGENT_KEY to the key from \"blazelog agent create\"")
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("the agent key contains characters no key has")
	}
	return key, nil
}
