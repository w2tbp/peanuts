package channel

import (
	"context"
	"fmt"
	"testing"
)

func TestOpenStreamDeliveryExplicitRejectionDoesNotRetrySameAnchor(t *testing.T) {
	d, fa := newTestDispatcher(Capabilities{Markdown: true}, DispatcherOptions{AnchorCooldown: 0})
	var passiveAttempts int
	fa.fail = func(m Outbound) error {
		if m.ReplyTo != nil {
			passiveAttempts++
			if m.ReplyTo.MsgID == "m1" {
				return fmt.Errorf("%w: expired", ErrPassiveReplyRejected)
			}
		}
		return nil
	}
	d.Remember(ScopeC2C, "U1", ReplyRef{MsgID: "m1"})
	ref := ReplyRef{MsgID: "m1"}
	part := Outbound{Scope: ScopeC2C, PeerID: "U1", Kind: OutKindText, Text: "hi", ReplyTo: &ref}

	_, active, _, err := d.openStreamDelivery(context.Background(), part)
	if err != nil {
		t.Fatalf("openStreamDelivery: %v", err)
	}
	if !active {
		t.Fatal("expected active fallback after explicit anchor rejection")
	}
	if passiveAttempts != 1 {
		t.Fatalf("passive attempts = %d, want 1 (no retry of rejected explicit anchor)", passiveAttempts)
	}
	sent := fa.snapshot()
	if len(sent) != 1 || sent[0].ReplyTo != nil {
		t.Fatalf("expected a single active fallback send, got %+v", sent)
	}
}
