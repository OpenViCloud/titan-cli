package command

import (
	"net/http"
	"time"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

const (
	sendAttempts = 3
	sendPause    = 2 * time.Second
)

// SendAgainWhileLost sends a create that carries an Idempotency-Key, and sends it again with the same key while its
// answer is lost (no answer, 502, 503 or 504), at most three sends in all: the server makes one resource however
// many times the create arrives (titan-ops architecture/http-contract.md#idempotency-key). send makes one request
// and returns its answer; success is the status that means the create was taken.
func SendAgainWhileLost(clock wait.Clock, success int, send func() (*http.Response, []byte, error)) error {
	var lastErr error
	for attempt := 1; attempt <= sendAttempts; attempt++ {
		if attempt > 1 {
			clock.Sleep(sendPause)
		}
		httpResponse, body, err := send()
		if err != nil {
			lastErr = err
			continue
		}
		if httpResponse.StatusCode == success {
			return nil
		}
		lastErr = output.Explain(api.ProblemOf(httpResponse, body))
		answerLost := httpResponse.StatusCode == http.StatusBadGateway || httpResponse.StatusCode == http.StatusServiceUnavailable ||
			httpResponse.StatusCode == http.StatusGatewayTimeout
		if !answerLost {
			return lastErr
		}
	}
	return lastErr
}
