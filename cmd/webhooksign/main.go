// Command webhooksign sends a signed sample webhook to the local API.
// It reads WEBHOOK_SECRET and ORIGIN_AUTH from the environment. Optional WEBHOOK_URL
// targets another host (then ORIGIN_AUTH is not needed: Cloudflare adds it);
// CF_ACCESS_CLIENT_ID and CF_ACCESS_CLIENT_SECRET add the Cloudflare Access
// service-token headers; WEBHOOK_SUBJECT and WEBHOOK_BODY override the sample text.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/httpapi"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/intake"
)

func main() {
	secret := os.Getenv("WEBHOOK_SECRET")
	if secret == "" {
		fmt.Fprintln(os.Stderr, "webhooksign: WEBHOOK_SECRET is empty")
		os.Exit(1)
	}
	origin := os.Getenv("ORIGIN_AUTH")
	url := os.Getenv("WEBHOOK_URL")
	if origin == "" && url == "" {
		fmt.Fprintln(os.Stderr, "webhooksign: ORIGIN_AUTH is empty")
		os.Exit(1)
	}
	if url == "" {
		url = "http://localhost:8080/v1/webhooks/cases"
	}
	ref := "sample-1"
	if len(os.Args) > 1 {
		ref = os.Args[1]
	}
	subject, text := "Where is my order?", "My order has not arrived yet."
	if v := os.Getenv("WEBHOOK_SUBJECT"); v != "" {
		subject = v
	}
	if v := os.Getenv("WEBHOOK_BODY"); v != "" {
		text = v
	}
	body := []byte(fmt.Sprintf(`{"external_ref":%q,"subject":%q,"body":%q,"customer_email":"customer@example.com"}`, ref, subject, text))
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body)) //nolint:gosec // operator-supplied URL, dev tool
	if err != nil {
		fmt.Fprintln(os.Stderr, "webhooksign:", err)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set(httpapi.HeaderOriginAuth, origin)
	}
	if id, sec := os.Getenv("CF_ACCESS_CLIENT_ID"), os.Getenv("CF_ACCESS_CLIENT_SECRET"); id != "" && sec != "" {
		req.Header.Set("CF-Access-Client-Id", id)
		req.Header.Set("CF-Access-Client-Secret", sec)
	}
	req.Header.Set(intake.HeaderTimestamp, ts)
	req.Header.Set(intake.HeaderSignature, intake.Sign([]byte(secret), ts, body))
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req) //nolint:gosec // operator-supplied URL, dev tool
	if err != nil {
		fmt.Fprintln(os.Stderr, "webhooksign:", err)
		os.Exit(1)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	fmt.Printf("%d %s", resp.StatusCode, out)
}
