package apprise

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/types"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

type Request struct {
	Title string   `json:"title,omitempty"`
	Body  string   `json:"body"`
	Tags  []string `json:"tags,omitempty"`
	Urls  []string `json:"urls,omitempty"`
}

type ErrorMsg struct {
	Error string `json:"error"`
}

func Notify(title, msg string, config types.AppriseConfig) error {
	payload := Request{
		Title: title,
		Body:  msg,
		Urls:  config.Urls,
		Tags:  config.Tags,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	if !strings.HasSuffix(config.Url, "/") {
		config.Url += "/"
	}

	url := config.Url + "notify/"

	if config.Config != "" {
		url += config.Config
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewBuffer(jsonData))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	errormsg := ErrorMsg{}
	if len(bytes.TrimSpace(body)) > 0 {
		if unmarshalErr := json.Unmarshal(body, &errormsg); unmarshalErr != nil {
			if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
				return fmt.Errorf("received status %d from %s: %s", resp.StatusCode, url, strings.TrimSpace(string(body)))
			}
			return unmarshalErr
		}
	}

	if errormsg.Error != "" {
		return errors.New(errormsg.Error)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("received status %d from %s", resp.StatusCode, url)
	}

	return nil
}
