package common

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"resty.dev/v3"
)

// CentrifugoEnabled reports whether realtime is configured. Centrifugo is optional:
// without CENTRIFUGO_API_KEY and CENTRIFUGO_TOKEN_HMAC_SECRET_KEY, publishing does
// nothing and the realtime token endpoints answer 503.
func CentrifugoEnabled() bool {
	return ENV.CENTRIFUGO_API_KEY != "" && ENV.CENTRIFUGO_TOKEN_HMAC_SECRET_KEY != ""
}

// centrifugoReply is the body of a server API response. Centrifugo answers 200 even
// when the command fails and puts the failure in "error".
type centrifugoReply struct {
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// centrifugoPublishTimeout bounds how long a publish can delay the request that
// triggered it when Centrifugo does not answer.
const centrifugoPublishTimeout = 2 * time.Second

// Centrifugo publishes to channels through Centrifugo's HTTP server API.
type Centrifugo struct {
	http    *resty.Client
	apiURL  string
	apiKey  string
	enabled bool
}

// NewCentrifugo returns a publisher configured from CENTRIFUGO_API_URL and
// CENTRIFUGO_API_KEY. When Centrifugo is not configured, Publish does nothing.
func NewCentrifugo() *Centrifugo {
	return &Centrifugo{
		http:    resty.New(),
		apiURL:  ENV.CENTRIFUGO_API_URL,
		apiKey:  ENV.CENTRIFUGO_API_KEY,
		enabled: CentrifugoEnabled(),
	}
}

// Publish sends data to a channel. It does nothing when Centrifugo is not configured.
// It is synchronous, so events keep the order of the writes, and gives up after
// centrifugoPublishTimeout.
func (c *Centrifugo) Publish(ctx context.Context, channel string, data any) error {
	if !c.enabled {
		return nil
	}

	var reply centrifugoReply
	resp, err := c.http.R().
		SetContext(ctx).
		SetTimeout(centrifugoPublishTimeout).
		SetHeader("X-API-Key", c.apiKey).
		SetBody(map[string]any{"channel": channel, "data": data}).
		SetResult(&reply).
		Post(c.apiURL + "/publish")
	if err != nil {
		return fmt.Errorf("centrifugo publish to %s: %w", channel, err)
	}
	if resp.StatusCode() != http.StatusOK {
		return fmt.Errorf("centrifugo publish to %s: HTTP %d: %s", channel, resp.StatusCode(), resp.String())
	}
	if reply.Error != nil {
		return fmt.Errorf("centrifugo publish to %s: error %d: %s", channel, reply.Error.Code, reply.Error.Message)
	}
	return nil
}
