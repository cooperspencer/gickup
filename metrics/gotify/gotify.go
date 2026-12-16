package gotify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/types"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

func Notify(title, msg string, config types.PushConfig) error {
	if !strings.HasSuffix(config.Url, "/") {
		config.Url += "/"
	}

	endpoint := fmt.Sprintf("%smessage?token=%s", config.Url, url.QueryEscape(config.Token))

	payload := map[string]string{}
	payload["message"] = msg
	payload["title"] = title

	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, bytes.NewBuffer(body))
	if err != nil {
		return err
	}

	req.Header.Add("Content-Type", "application/json")

	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("received status %d from %s", res.StatusCode, config.Url)
	}

	return nil
}
