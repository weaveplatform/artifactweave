package mail

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitSenderRevocation(t *testing.T) {
	for _, mode := range []string{"implicit TLS", "STARTTLS"} {
		t.Run(mode, func(t *testing.T) {
			revocationtest.Cases(t, revocationtest.New(t), "mail", func(t *testing.T, f *revocationtest.Fixture, set *revocation.Set) func() error {
				r := newReceiver(t, receiverOptions{implicit: mode == "implicit TLS", startTLS: mode == "STARTTLS", certificate: &f.TLS})
				server := r.server(t)
				server.SSL, server.TLS = mode == "implicit TLS", mode == "STARTTLS"
				sender := Sender{RootCAs: f.Roots, Revocation: set}
				return func() error { return sender.Send(t.Context(), server, sampleMessage(), nil) }
			})
		})
	}
}
