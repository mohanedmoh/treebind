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

package main

import (
	"os"
	"strings"
	"testing"
)

// The receiver of the webhook of a Git host is off unless it is asked for, and an address that cannot be one stops the
// operator, so that a typo does not leave it with no receiver and no sign of it.
func TestTheReceiverOfTheWebhookIsOffUnlessItIsGivenAnAddress(t *testing.T) {
	for value, want := range map[string]string{
		"": "", "0": "", ":8082": ":8082", "0.0.0.0:8082": "0.0.0.0:8082", "127.0.0.1:9000": "127.0.0.1:9000",
		"[::]:8082": "[::]:8082", "localhost:8082": "localhost:8082",
	} {
		got, err := parseWebhookReceiverAddress(value)
		if err != nil || got != want {
			t.Errorf("%q: %q, %v, want %q and no error", value, got, err, want)
		}
	}
	for _, value := range []string{
		"8082", ":", "host", ":0", ":65536", ":-1", ":port", "a:b:c", " :8082", ":8082 ", "http://:8082", ":08082", ":+8082",
	} {
		if _, err := parseWebhookReceiverAddress(value); err == nil || !strings.Contains(err.Error(), webhookReceiverEnv) {
			t.Errorf("%q: error %v, want one that names %s", value, err, webhookReceiverEnv)
		}
	}
}

// main cannot be run in a test, so this holds the wiring as it reads: the flag defaults to the variable, a bad value
// stops the operator, the server is added to the manager only when there is an address, and it reads the Treebinds from
// the cache and the pods past it.
func TestTheReceiverOfTheWebhookIsWiredIntoTheManagerOnlyWhenItIsAsked(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	// What gofmt aligns is read as one space.
	text := strings.Join(strings.Fields(string(source)), " ")
	for _, want := range []string{
		`flag.StringVar(&webhookReceiverAddress, "webhook-receiver-bind-address", os.Getenv(webhookReceiverEnv)`,
		`parseWebhookReceiverAddress(webhookReceiverAddress)`,
		`Invalid --webhook-receiver-bind-address`,
		`if receiverAddress != "" {`,
		`&webhookreceiver.Server{`,
		`Reader: mgr.GetClient()`,
		`&controller.WebhookForwarder{Agents: agents, APIReader: mgr.GetAPIReader()}`,
		`Record: treebindMetrics.RecordWebhookDelivery`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("main.go does not hold %q", want)
		}
	}
	if strings.Count(text, "statusclient.ServiceAccountTokens{") != 1 {
		t.Error("main.go makes more than one source of tokens: the poller and the receiver share one, " +
			"so that a token is asked for once")
	}
}
