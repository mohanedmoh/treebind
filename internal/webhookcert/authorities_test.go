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

package webhookcert

import (
	"bytes"
	"testing"
	"time"
)

func joined(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestTheAuthorityOfAReplicaIsAddedToAnEmptyBundle(t *testing.T) {
	own := mustGenerate(t, testNow).CA

	got := mergeAuthorities(nil, testNow, own)

	if !bytes.Equal(got, own) {
		t.Errorf("mergeAuthorities() = %q, want the authority alone", got)
	}
}

func TestTheAuthoritiesOfOtherReplicasStayWhileTheyAreGood(t *testing.T) {
	other, own := mustGenerate(t, testNow).CA, mustGenerate(t, testNow).CA

	got := mergeAuthorities(other, testNow.Add(day), own)

	if want := joined(other, own); !bytes.Equal(got, want) {
		t.Errorf("mergeAuthorities() = %q, want the other replica's authority and then this one's", got)
	}
}

func TestAnAuthorityThatHasExpiredLeavesTheBundle(t *testing.T) {
	old := mustGenerate(t, testNow).CA
	own := mustGenerate(t, testNow.Add(3*day)).CA

	got := mergeAuthorities(old, testNow.Add(3*day), own)

	if !bytes.Equal(got, own) {
		t.Errorf("mergeAuthorities() = %q, want the expired authority gone", got)
	}
}

func TestWhatIsNotACertificateLeavesTheBundle(t *testing.T) {
	own := mustGenerate(t, testNow).CA
	junk := []byte("-----BEGIN CERTIFICATE-----\nbm90IGEgY2VydGlmaWNhdGU=\n-----END CERTIFICATE-----\n")

	got := mergeAuthorities(joined(junk, []byte("text outside a block\n")), testNow, own)

	if !bytes.Equal(got, own) {
		t.Errorf("mergeAuthorities() = %q, want only the authority", got)
	}
}

func TestAnAuthorityThatIsThereAlreadyIsNotAddedAgainAndTheBundleIsLeftAsItWas(t *testing.T) {
	other, own := mustGenerate(t, testNow).CA, mustGenerate(t, testNow).CA
	existing := joined(other, own)

	got := mergeAuthorities(existing, testNow, own)

	if !bytes.Equal(got, existing) {
		t.Errorf("mergeAuthorities() = %q, want the bundle as it was", got)
	}
}

func TestTheAuthoritiesOfAReplicaThatStopsAreRemovedAndTheOthersStay(t *testing.T) {
	other, mine := mustGenerate(t, testNow).CA, mustGenerate(t, testNow).CA
	older := mustGenerate(t, testNow).CA

	got := mergeAuthorities(joined(other, older, mine), testNow, nil, mine, older)

	if !bytes.Equal(got, other) {
		t.Errorf("mergeAuthorities() = %q, want the other replica's authority alone", got)
	}
}

func TestRemovingWhatIsNotThereLeavesTheBundleAsItWas(t *testing.T) {
	other := mustGenerate(t, testNow).CA
	mine := mustGenerate(t, testNow).CA

	got := mergeAuthorities(other, testNow, nil, mine)

	if !bytes.Equal(got, other) {
		t.Errorf("mergeAuthorities() = %q, want the bundle as it was", got)
	}
}

// Replicas that crash after they trust add an authority each time, and a configuration holds only so much: the bundle keeps the
// newest authorities that are there and always the one that is added.
func TestTheBundleHoldsAtMostAFixedNumberOfAuthoritiesAndKeepsTheNewestAndTheOneAdded(t *testing.T) {
	var existing, newest []byte
	for n := range maxAuthorities + 8 {
		authority := mustGenerate(t, testNow.Add(time.Duration(n)*time.Minute)).CA
		existing = append(existing, authority...)
		newest = authority
	}
	oldest := mustGenerate(t, testNow.Add(-time.Hour)).CA
	own := mustGenerate(t, testNow.Add(-2*time.Hour)).CA // older than all of them, and still added
	existing = joined(oldest, existing)

	got := mergeAuthorities(existing, testNow.Add(time.Hour), own)

	if held := len(derOf(got)); held != maxAuthorities {
		t.Errorf("the bundle holds %d authorities, want %d", held, maxAuthorities)
	}
	if !bytes.Contains(got, own) {
		t.Errorf("the authority that was added was dropped to make room")
	}
	if !bytes.Contains(got, newest) {
		t.Errorf("the newest authority was dropped")
	}
	if bytes.Contains(got, oldest) {
		t.Errorf("the oldest authority was kept")
	}
}
