package graph

import (
	"context"
	"fmt"
	"log/slog"
	"math"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Me returns the authenticated user's profile.
func (c *Client) Me(ctx context.Context) (*User, error) {
	c.logger.Debug("fetching authenticated user profile")

	ur, err := getJSON[userResponse](ctx, c, "/me", "user")
	if err != nil {
		return nil, err
	}

	user := ur.toUser()

	c.logger.Debug("fetched user profile",
		slog.String("id", user.ID),
		slog.String("display_name", user.DisplayName),
	)

	return &user, nil
}

// Drives returns all drives accessible to the authenticated user.
// Retries on transient 403 from /me/drives — Microsoft Graph occasionally
// returns "accessDenied" during token propagation even with a valid token.
func (c *Client) Drives(ctx context.Context) ([]Drive, error) {
	c.logger.Debug("listing accessible drives")

	return doDocumentedGraphQuirkRetry(ctx, c, documentedGraphQuirkSpec{
		name:   QuirkDrivesTokenPropagation,
		policy: c.policies.driveDiscovery,
		match:  isTransientDrivesDiscoveryError,
	}, func() ([]Drive, error) {
		drives, err := c.drivesList(ctx)
		if err != nil {
			return nil, err
		}

		return c.normalizeDrives(ctx, drives)
	})
}

// drivesList performs a single GET /me/drives call without retry.
func (c *Client) drivesList(ctx context.Context) ([]Drive, error) {
	drives, err := c.fetchAllDrives(ctx, "/me/drives", "drives")
	if err != nil {
		return nil, err
	}

	c.logger.Debug("listed drives",
		slog.Int("count", len(drives)),
	)

	return drives, nil
}

// fetchAllDrives reads a whole drive listing.
func (c *Client) fetchAllDrives(ctx context.Context, apiPath string, subject string) ([]Drive, error) {
	listed, _, err := listPages[driveResponse](ctx, c, apiPath, "listing "+subject, subject, math.MaxInt)
	if err != nil {
		return nil, err
	}

	var drives []Drive
	for i := range listed {
		drives = append(drives, listed[i].toDrive())
	}

	return drives, nil
}

// normalizeDrives applies Graph discovery quirks after a successful /me/drives
// response. Personal accounts expose hidden Photos/album system drives through
// /me/drives; they look like normal personal drives but fail when used. The
// only authoritative primary-drive source for Personal accounts is /me/drive,
// so replace every personal entry with that single drive before returning.
func (c *Client) normalizeDrives(ctx context.Context, drives []Drive) ([]Drive, error) {
	if !hasPersonalDrive(drives) {
		return drives, nil
	}

	primary, err := c.PrimaryDrive(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetching primary drive: %w", err)
	}

	normalized := replacePersonalDrives(drives, *primary)

	c.logger.Debug("normalized personal drive discovery",
		slog.Int("raw_count", len(drives)),
		slog.Int("normalized_count", len(normalized)),
		slog.String("primary_drive_id", primary.ID.String()),
	)

	return normalized, nil
}

func hasPersonalDrive(drives []Drive) bool {
	for _, drive := range drives {
		if drive.DriveType == driveid.DriveTypePersonal {
			return true
		}
	}

	return false
}

func replacePersonalDrives(drives []Drive, primary Drive) []Drive {
	normalized := make([]Drive, 0, len(drives))
	insertedPrimary := false

	for _, drive := range drives {
		if drive.DriveType != driveid.DriveTypePersonal {
			normalized = append(normalized, drive)
			continue
		}

		if insertedPrimary {
			continue
		}

		normalized = append(normalized, primary)
		insertedPrimary = true
	}

	return normalized
}

// PrimaryDrive returns the authenticated user's primary OneDrive via GET /me/drive.
// This is the correct way to discover the user's main drive. Do NOT use Drives()[0]
// because /me/drives returns phantom system drives (Photos face crops, album
// metadata) in non-deterministic order on personal accounts. These system drives
// return HTTP 400 "ObjectHandle is Invalid" when accessed.
func (c *Client) PrimaryDrive(ctx context.Context) (*Drive, error) {
	c.logger.Debug("fetching primary drive")

	dr, err := getJSON[driveResponse](ctx, c, "/me/drive", "primary drive")
	if err != nil {
		return nil, err
	}

	drive := dr.toDrive()

	c.logger.Debug("fetched primary drive",
		slog.String("id", drive.ID.String()),
		slog.String("name", drive.Name),
		slog.String("drive_type", drive.DriveType),
	)

	return &drive, nil
}

// Drive returns a specific drive by ID.
func (c *Client) Drive(ctx context.Context, driveID driveid.ID) (*Drive, error) {
	c.logger.Debug("fetching drive",
		slog.String("drive_id", driveID.String()),
	)

	path, err := driveRoute(driveID, "")
	if err != nil {
		return nil, err
	}

	dr, err := getJSON[driveResponse](ctx, c, path, "drive")
	if err != nil {
		return nil, err
	}

	drive := dr.toDrive()

	c.logger.Debug("fetched drive",
		slog.String("id", drive.ID.String()),
		slog.String("name", drive.Name),
		slog.String("drive_type", drive.DriveType),
	)

	return &drive, nil
}

// Organization returns the authenticated user's organization.
// Microsoft Graph supports delegated organization reads for work or school
// accounts, not personal Microsoft accounts. Business/education accounts return
// the first organization's display name, which is used for sync directory
// naming (e.g., "~/OneDrive - Contoso").
func (c *Client) Organization(ctx context.Context) (*Organization, error) {
	c.logger.Debug("fetching user organization")

	orgResp, err := getJSON[orgResponse](ctx, c, "/me/organization", "organization")
	if err != nil {
		return nil, err
	}

	org := &Organization{}
	if len(orgResp.Value) > 0 {
		org.DisplayName = orgResp.Value[0].DisplayName
	}

	c.logger.Debug("fetched organization",
		slog.String("display_name", org.DisplayName),
		slog.Bool("has_org", len(orgResp.Value) > 0),
	)

	return org, nil
}
