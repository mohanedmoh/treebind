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

package app

import (
	"bytes"
	"errors"
	"os"

	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/agent/webhook"
)

// takeDelivery checks a delivery of the webhook of the Git host that the operator forwarded, against the secret of the Treebind, and asks
// the pull loop for a pull when it is a push (docs/adr/0087). Nothing of what the delivery says is used beyond that: a push that is
// right is a reason to pull, and the pull finds what changed. The secret is read at each delivery, so that a Secret that is changed is
// used by the next one, and a line break at the end of the file, which a file made by a person has, is not part of it. A secret that cannot
// be read is not taken for an empty one, and what is wrong with it goes in the log and not in the answer.
func (a *agent) takeDelivery(delivery status.Delivery) (webhook.Kind, error) {
	secret, err := os.ReadFile(a.Config.WebhookSecretFile)
	if err != nil {
		a.Logger.Warn("the secret of the webhook cannot be read", "error", err)
		return "", err
	}
	secret = bytes.TrimRight(secret, "\r\n")
	kind, err := webhook.Verify(webhook.Provider(a.Config.WebhookProvider), secret, delivery.Header, delivery.Body)
	if err != nil && !errors.Is(err, webhook.ErrSignature) && !errors.Is(err, webhook.ErrIgnored) {
		// What is wrong is with the settings of this agent and not with the delivery, which the caller is not told.
		a.Logger.Warn("the secret of the webhook cannot be used", "error", err)
	}
	if err != nil || kind != webhook.Push {
		return kind, err
	}
	nudge := a.nudge.Load()
	if nudge == nil {
		return "", webhook.ErrStandby
	}
	// A nudge that has not been taken yet is the same nudge: signals that come together are one pull.
	select {
	case *nudge <- struct{}{}:
	default:
	}
	a.Logger.Info("a push of the Git host asked for a pull")
	return kind, nil
}
