package permit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// RekorLogInfoURL is the public Rekor log's read-only info endpoint. cosign signs to the public
// Rekor unless told otherwise, and GlassOps never tells it otherwise.
const RekorLogInfoURL = "https://rekor.sigstore.dev/api/v1/log"

// rekorProbeTimeout bounds the probe, so a failed sign is never held up for long.
const rekorProbeTimeout = 10 * time.Second

// rekorReplyMax is the most bytes of Rekor's reply a probe keeps, after masking.
const rekorReplyMax = 300

// rekorReadMax is the most bytes of Rekor's reply a probe reads before masking.
const rekorReadMax = 4096

// RekorProbe is what one read of the Rekor log info endpoint saw. cosign does not print the
// HTTP status of a failed upload, so gate makes this read after a failed sign to tell an
// unreachable log from one that answers. A read can succeed while writes fail, so it is a hint,
// never proof.
type RekorProbe struct {
	URL string `json:"url"`
	// Status is the HTTP status, or 0 when no reply came.
	Status int `json:"status"`
	// Error is why no reply came, such as a timeout or a refused connection.
	Error     string `json:"error,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
	// Reply is the start of the reply body, masked and cut to 300 bytes.
	Reply string `json:"reply,omitempty"`
}

// rekorClient is the HTTP client the probe uses. Tests replace it.
var rekorClient = &http.Client{Timeout: rekorProbeTimeout}

// ProbeRekor makes one GET to RekorLogInfoURL and reports what came back. It sends no
// credentials of its own and writes nothing to the log. Like cosign, it uses the job's proxy
// settings, such as HTTPS_PROXY.
func ProbeRekor(ctx context.Context) RekorProbe {
	return probeRekor(ctx, RekorLogInfoURL)
}

func probeRekor(ctx context.Context, url string) RekorProbe {
	ctx, cancel := context.WithTimeout(ctx, rekorProbeTimeout)
	defer cancel()
	pr := RekorProbe{URL: url}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		pr.Error = err.Error()
		pr.ElapsedMS = time.Since(start).Milliseconds()
		return pr
	}
	resp, err := rekorClient.Do(req)
	if err != nil {
		pr.Error = maskCosign(probeError(err))
		pr.ElapsedMS = time.Since(start).Milliseconds()
		return pr
	}
	defer resp.Body.Close()
	pr.Status = resp.StatusCode
	// Mask before cutting, so a value split by the cut is still masked.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, rekorReadMax))
	reply := strings.TrimSpace(maskCosign(string(body)))
	if len(reply) > rekorReplyMax {
		reply = reply[:rekorReplyMax]
	}
	pr.Reply = strings.ToValidUTF8(reply, "")
	pr.ElapsedMS = time.Since(start).Milliseconds()
	return pr
}

// probeError names a failed request without the URL, which the probe already records.
func probeError(err error) string {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) && ue.Unwrap() != nil {
		return ue.Unwrap().Error()
	}
	return err.Error()
}
