//go:build e2e

package acceptance

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (p *upstreamProbe) preparePublicModuleArchive() {
	const category = "module-original-archive"
	req, err := http.NewRequestWithContext(p.ctx, http.MethodGet, p.pin.URL, nil)
	if err != nil {
		p.fail(category, "local_configuration", "invalid original archive pin URL")
	}
	client := http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(req)
	if err != nil {
		p.fail(category, "retrieval_failure", "bounded upstream archive GET did not complete")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		p.fail(category, "retrieval_failure", fmt.Sprintf("upstream archive GET returned HTTP %d", response.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, upstreamBodyLimit+1))
	if err != nil || len(data) > upstreamBodyLimit {
		p.fail(category, "protocol_assertion", "upstream archive body incomplete or exceeds 16 MiB")
	}
	digest, err := verifyPublicModuleDigest(data, p.pin.SHA256)
	event := upstreamEvent{
		Category:  category,
		Outcome:   "pass",
		Status:    response.StatusCode,
		Bytes:     len(data),
		SHA256:    digest,
		Assertion: "original public archive SHA-256 matches immutable fixture pin",
	}
	if err != nil {
		event.Outcome = "protocol_assertion"
		event.Assertion = err.Error()
		p.record(event)
		p.t.Fatal(err)
	}
	p.record(event)

	var pin struct {
		Commit string `json:"commit"`
	}
	p.decode(p.pins["terraform-module"], &pin)
	root := "terraform-null-label-" + pin.Commit
	target := strings.TrimPrefix(p.w.url, "http://") + "/" + p.repo() + "__cloudposse/label/null"
	p.moduleArchive, err = expectedPublicModuleArchive(data, root, target)
	if err != nil {
		p.fail(category, "local_configuration", err.Error())
	}
}
