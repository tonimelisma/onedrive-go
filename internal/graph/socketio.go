package graph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

type socketIOEndpointResponse struct {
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

	decoded, err := getJSON[socketIOEndpointResponse](ctx, c, route, "socket.io endpoint")
	if err != nil {
		return nil, err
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

	// The notification URL stays out of the log: it is a credential.
	c.logger.Debug("fetched the notification endpoint",
		slog.String("drive_id", driveID.String()),
		slog.Time("expires", expiration),
	)

	return &SocketIOEndpoint{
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
