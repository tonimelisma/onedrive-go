package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

// newControlRequest is one request to the running sync, body as its JSON
// body, nil for none. It holds the package's one encode that is not command
// output, so the forbidigo rule in .golangci.yml exempts this file by name.
func newControlRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode control request: %w", err)
		}
		payload = encoded
	}

	req, err := http.NewRequestWithContext(ctx, method, synccontrol.HTTPBaseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build control request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	return req, nil
}
