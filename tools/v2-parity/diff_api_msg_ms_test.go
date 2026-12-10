package main

import (
	"path/filepath"
	"testing"
)

func TestAPIMsgMsDifferentialGoFixturesSelfConsistent(t *testing.T) {
	t.Parallel()

	fakeEmby := newMsgMsDiffFakeEmbyServer()
	defer fakeEmby.Close()

	msInput := msgMsDiffMediaServerInput(fakeEmby.URL())
	msOut, err := msgMsDiffRunGoProbe(msInput, msgMsDiffWebPushCryptoFixture{})
	if err != nil {
		t.Fatalf("msgMsDiffRunGoProbe(mediaserver) failed: %v", err)
	}
	if !msOut.OK || len(msOut.Results) != len(msInput.Requests) {
		t.Fatalf("mediaserver results mismatch: ok=%v got=%d want=%d", msOut.OK, len(msOut.Results), len(msInput.Requests))
	}

	fakeWebPush := newMsgMsDiffFakeWebPushServer()
	defer fakeWebPush.Close()

	cryptoFix, err := msgMsDiffGenerateWebPushCrypto()
	if err != nil {
		t.Fatalf("msgMsDiffGenerateWebPushCrypto failed: %v", err)
	}
	mwInput, err := msgMsDiffMessageWebhookInput(fakeEmby.URL(), fakeWebPush.URL(), cryptoFix)
	if err != nil {
		t.Fatalf("msgMsDiffMessageWebhookInput failed: %v", err)
	}
	mwOut, err := msgMsDiffRunGoProbe(mwInput, cryptoFix)
	if err != nil {
		t.Fatalf("msgMsDiffRunGoProbe(message_webhook) failed: %v", err)
	}
	if !mwOut.OK || len(mwOut.Results) != len(mwInput.Requests) {
		t.Fatalf("message_webhook results mismatch: ok=%v got=%d want=%d", mwOut.OK, len(mwOut.Results), len(mwInput.Requests))
	}
}

func TestAPIMsgMsDifferentialAgainstLiveV2(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	v2Root := detectV2Root(repoRoot, "")
	if v2Root == "" {
		if isV2ParityRequired() {
			t.Fatalf("V2_PARITY_REQUIRE is set, but no moviepilot_v2 checkout was found (set V2_PARITY_ROOT)")
		}
		t.Skip("no local moviepilot_v2 checkout detected (set V2_PARITY_ROOT to run live V2 msg/ms differential tests)")
	}

	suites := []struct {
		name string
		fn   func(repoRoot, v2Root, v2Python string, addResult func(domain, item string, ok bool, detail string)) (APIDiffStats, error)
	}{
		{name: "mediaserver", fn: evaluateAPIMediaServerDifferential},
		{name: "message_webhook", fn: evaluateAPIMessageWebhookDifferential},
	}

	for _, suite := range suites {
		t.Run(suite.name, func(t *testing.T) {
			type mismatch struct {
				domain string
				item   string
				detail string
			}
			var mismatches []mismatch
			stats, err := suite.fn(repoRoot, v2Root, "", func(domain, item string, ok bool, detail string) {
				if ok {
					t.Logf("[PASS] [%s] %s: %s", domain, item, detail)
					return
				}
				mismatches = append(mismatches, mismatch{domain: domain, item: item, detail: detail})
			})
			if err != nil {
				t.Fatalf("evaluate %s failed: %v", suite.name, err)
			}
			t.Logf("Live V2-vs-Go Msg/MS Differential (%s): %d/%d passed (%d failed)",
				stats.Domain, stats.Passed, stats.Total, stats.Failed,
			)
			for _, m := range mismatches {
				t.Errorf("[%s] %s: %s", m.domain, m.item, m.detail)
			}
		})
	}
}
