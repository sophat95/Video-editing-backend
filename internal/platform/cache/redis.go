// Package cache opens the Redis client. Keys follow `cao:v1:<entity>:...` (naming-conventions).
package cache

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

const Prefix = "cao:v1:"

func Open(ctx context.Context, url string) (*redis.Client, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("redis url: %w", err)
	}
	c := redis.NewClient(opt)
	if err := c.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return c, nil
}
