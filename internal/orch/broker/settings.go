package broker

import (
	"context"
	"time"
)

// docs/61 S-D2: settings_view is an unsigned read of counts and a build id.
const OpSettingsView = "settings_view"

func init() {
	// The broker's own limit is 5 s; plus a margin for connecting and writing.
	defaultTimeouts[OpSettingsView] = 8 * time.Second
}

// SettingsView reads the broker's `settings_view` reply as raw bytes: the
// caller (api) validates the shape strictly and treats anything unexpected as
// an unavailable broker. No arguments, no side effect.
func (c *Client) SettingsView(ctx context.Context) ([]byte, *OpError) {
	res, oerr := c.Do(ctx, OpSettingsView, map[string]any{})
	if oerr != nil {
		return nil, oerr
	}
	return res, nil
}
