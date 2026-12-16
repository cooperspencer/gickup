package heartbeat

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog/log"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

// Send pings the configured heartbeat URLs.
//
// On a successful backup run, conf.URLs is pinged. On a failed run,
// conf.FailureURLs is pinged instead, so monitoring services such as
// healthchecks.io that expose a dedicated "failure" endpoint can be
// notified immediately instead of only alerting once the regular
// heartbeat times out.
func Send(conf types.HeartbeatConfig, success bool) {
	urls := conf.URLs
	if !success {
		urls = conf.FailureURLs
	}

	for _, u := range urls {
		log.Info().Str("url", u).Bool("success", success).Msg("sending heartbeat")
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
		if err != nil {
			log.Error().Str("monitoring", "heartbeat").Str("url", u).Msg(err.Error())
			continue
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			log.Error().Str("monitoring", "heartbeat").Str("url", u).Msg(err.Error())
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			log.Error().Str("monitoring", "heartbeat").Str("url", u).Int("status", resp.StatusCode).Msg("heartbeat returned non-2xx status")
		}
		if err := resp.Body.Close(); err != nil {
			log.Error().Str("monitoring", "heartbeat").Str("url", u).Msg(err.Error())
		}
	}
}
