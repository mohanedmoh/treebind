/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package statusclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// maxAnswerBytes is how much of the body of the answer to a delivery is read, to let the connection end well. What the agent
// says in it is for its log and is not used: the answer is its status.
const maxAnswerBytes = 1 << 10

// DeliveryAnswer is what an agent answered to a delivery of the webhook of the Git host (docs/adr/0087). It is no failure of the
// call: the agent was reached, and said what it did with the delivery.
type DeliveryAnswer struct {
	// Status is the status of the answer: 202 for a push that asked for a pull, 200 for a ping, 204 for an event that starts
	// nothing, 401 for a signature that is not right, 503 for an agent that does not sync or is busy, and the others that
	// ADR 0087 lists.
	Status int
	// RetryAfter is the Retry-After header of the answer, as the agent wrote it, and is empty when it wrote none.
	RetryAfter string
}

// Deliver gives the agent of the Treebind a delivery of the webhook of its Git host, which is the headers that the host signed or
// named the event in, and the body as it came, and says what the agent answered. The agent checks the signature itself with the
// secret that is mounted in its pod: the operator never reads one.
//
// A call that got no answer is an *Error, as for Fetch. An agent that refuses the token of the operator, which it says with a 401
// and the challenge of the bearer token, is KindTokenRefused: that is the operator's to put right, and the Git host is not to be
// told that its signature is wrong. A 401 with no challenge is the agent's answer to a signature that is not right, and is
// returned as an answer. A redirect is an answer too, and is not followed (NewHTTPClient).
func (c *Client) Deliver(ctx context.Context, target Target, delivery status.Delivery) (*DeliveryAnswer, error) {
	address, err := c.Address(target)
	if err != nil {
		return nil, err
	}
	token, err := c.Tokens.Token(ctx, target.Audience)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Kind: KindTokenUnavailable, Message: "the operator could not get a token for the sync agent", Err: err}
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+status.WebhookPath, bytes.NewReader(delivery.Body))
	if err != nil {
		return nil, fmt.Errorf("build the request for the sync agent: %w", err)
	}
	for name, values := range delivery.Header {
		request.Header[name] = append([]string(nil), values...)
	}
	// The only token that goes is the operator's own.
	request.Header.Set("Authorization", "Bearer "+token)

	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, c.failed(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAnswerBytes))

	if response.StatusCode == http.StatusUnauthorized && response.Header.Get("WWW-Authenticate") != "" {
		c.Tokens.Forget(target.Audience, token)
		return nil, &Error{Kind: KindTokenRefused, Message: "the sync agent refused the operator's token"}
	}
	return &DeliveryAnswer{Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}, nil
}
