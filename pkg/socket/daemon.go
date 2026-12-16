package socket

import (
	"fmt"
	"time"
)

const dialRetryInterval = 15 * time.Millisecond

// DialWithRetry polls for the workspace socket until it becomes available or
// timeout expires. It always makes at least one connection attempt.
func DialWithRetry(workspaceRoot string, timeout time.Duration) (*Client, error) {
	deadline := time.Now().Add(timeout)
	for {
		client, err := Dial(workspaceRoot)
		if err == nil {
			return client, nil
		}
		if timeout <= 0 || !time.Now().Before(deadline) {
			return nil, err
		}
		remaining := time.Until(deadline)
		wait := dialRetryInterval
		if remaining < wait {
			wait = remaining
		}
		time.Sleep(wait)
	}
}

// DialOrStart connects to an existing server, or starts one and waits for it.
func DialOrStart(workspaceRoot string, startFn func() error, timeout time.Duration) (*Client, error) {
	client, err := Dial(workspaceRoot)
	if err == nil {
		return client, nil
	}
	if startFn == nil {
		return nil, err
	}
	if err := startFn(); err != nil {
		return nil, fmt.Errorf("start canopyls server: %w", err)
	}
	return DialWithRetry(workspaceRoot, timeout)
}

// Ping checks that the connected server responds to the ping method.
func (c *Client) Ping() error {
	_, err := c.Call("ping", nil)
	return err
}
