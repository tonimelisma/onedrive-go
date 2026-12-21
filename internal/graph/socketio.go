package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

type socketIOEndpointResponse struct {
	ID                 string `json:"id"`
	NotificationURL    string `json:"notificationUrl"`
	ExpirationDateTime string `json:"expirationDateTime"`
}

// SocketIOEndpoint fetches the outbound Socket.IO notification endpoint for a
// drive root. The returned notification URL is sensitive and validated before
// leaving the Graph boundary. The GET carries no body and so declares no
// Content-Type: nothing recorded shows the endpoint needs one, and on
// Personal it answered 200 without one (2026-11-12, LI-20261112-01).
func (c *Client) SocketIOEndpoint(ctx context.Context, driveID driveid.ID) (*SocketIOEndpoint, error) {
	route, err := driveRoute(driveID, "/root/subscriptions/socketIo")
	if err != nil {
		return nil, err
	}

	resp, err := c.do(ctx, http.MethodGet, route, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	var decoded socketIOEndpointResponse
	if decodeErr := json.NewDecoder(resp.Body).Decode(&decoded); decodeErr != nil {
		return nil, fmt.Errorf("graph: decoding socket.io endpoint response: %w", decodeErr)
	}

	if decoded.NotificationURL == "" {
		return nil, errors.New("graph: socket.io endpoint response missing notificationUrl")
	}

	notificationURL, err := c.validatedSocketIONotificationURL(SocketIONotificationURL(decoded.NotificationURL))
	if err != nil {
		return nil, fmt.Errorf("graph: invalid socket.io notification URL: %w", err)
	}

	var expiration time.Time
	if decoded.ExpirationDateTime != "" {
		expiration, err = time.Parse(time.RFC3339, decoded.ExpirationDateTime)
		if err != nil {
			return nil, fmt.Errorf("graph: parsing socket.io expiration: %w", err)
		}
	}

	// The notification URL and the endpoint's ID stay out of the log: the URL
	// is a credential.
	c.logger.Debug("fetched the notification endpoint",
		slog.String("drive_id", driveID.String()),
		slog.Time("expires", expiration),
	)

	return &SocketIOEndpoint{
		ID:              decoded.ID,
		NotificationURL: SocketIONotificationURL(notificationURL),
		ExpirationTime:  expiration,
	}, nil
}

func (c *Client) validatedSocketIONotificationURL(raw SocketIONotificationURL) (string, error) {
	parsed, err := url.Parse(string(raw))
	if err != nil {
		return "", errors.New("graph: parsing socket.io notification URL: invalid URL")
	}

	if err := c.validators.socketIO(parsed); err != nil {
		return "", err
	}

	return parsed.String(), nil
}
