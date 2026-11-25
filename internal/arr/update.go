package arr

import (
	"context"
	"fmt"
	"io"

	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// Update reads entry 0 of the app's /update list: the newest release on its
// branch. ok is false for an empty list. Each call makes the app ask its
// update service over the internet (it keeps no cache), so callers ask at
// most every 12 hours. The download link, hash and change notes are never
// decoded.
func (c *Client) Update(ctx context.Context) (updates.Release, bool, error) {
	path := c.api("/update")
	body, err := c.getSmall(ctx, path)
	if err != nil {
		return updates.Release{}, false, err
	}
	rel, ok, err := updates.DecodeRelease(body)
	if err != nil {
		return updates.Release{}, false, c.shapeError(path)
	}
	return rel, ok, nil
}

// UpdateHow reads how the app is updated (its package's update mechanism
// and message) from /system/status.
func (c *Client) UpdateHow(ctx context.Context) (updates.How, error) {
	path := c.api("/system/status")
	body, err := c.getSmall(ctx, path)
	if err != nil {
		return updates.How{}, err
	}
	how, err := updates.DecodeHow(body)
	if err != nil {
		return updates.How{}, c.shapeError(path)
	}
	return how, nil
}

// getSmall reads one GET answer of at most updates.MaxBody bytes, for the
// update and backup reads, which decode it field by field themselves.
func (c *Client) getSmall(ctx context.Context, path string) ([]byte, error) {
	resp, err := c.open(ctx, c.hc, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, updates.MaxBody+1))
	if err != nil {
		return nil, c.readFailure(path, err)
	}
	if len(body) > updates.MaxBody {
		return nil, fmt.Errorf("%s: GET %s: response larger than %d bytes", c.flavor, path, updates.MaxBody)
	}
	return body, nil
}

func (c *Client) shapeError(path string) error {
	return fmt.Errorf("%s: GET %s: response is not the expected JSON", c.flavor, path)
}
