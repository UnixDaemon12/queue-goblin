package arr

import (
	"context"

	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// Backups reads the app's backup list (/system/backup): each file's name,
// type, size and time, newest first, at most updates.MaxBackups. Never a
// file's path: that is the app's route that downloads the zip, which holds
// the app's key and every credential it keeps. Queue Goblin never reads anything
// under /system/backup/ or /backup/ (the pinned read list refuses them).
func (c *Client) Backups(ctx context.Context) ([]updates.Backup, error) {
	path := c.api("/system/backup")
	body, err := c.getSmall(ctx, path)
	if err != nil {
		return nil, err
	}
	list, err := updates.DecodeBackups(body)
	if err != nil {
		return nil, c.shapeError(path)
	}
	return list, nil
}

// BackupTask reads the Backup task's interval, lastExecution and
// lastStartTime from the task list (/system/task). The backup settings
// live in /config/host, next to the app's key and passwords, which Queue Goblin
// never reads; the task gives the interval without them.
func (c *Client) BackupTask(ctx context.Context) (updates.Task, error) {
	path := c.api("/system/task")
	body, err := c.getSmall(ctx, path)
	if err != nil {
		return updates.Task{}, err
	}
	task, err := updates.DecodeBackupTask(body)
	if err != nil {
		return updates.Task{}, c.shapeError(path)
	}
	return task, nil
}
