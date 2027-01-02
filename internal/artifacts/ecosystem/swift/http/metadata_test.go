package swifthttp_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// metadataOf is a metadata document with urls and a description, as JSON.
func metadataOf(t *testing.T, description string, urls ...string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"description": description, "repositoryURLs": urls})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Metadata over 900 characters keeps every member but the end of its
// description, and the release resolves (#2901).
func TestAccSwiftPublishShortensALongDescription(t *testing.T) {
	const gitURL = "https://git.example/acme/widget.git"
	// The characters of the document beside the description's own.
	frame := len(metadataOf(t, "", gitURL))
	for _, tc := range []struct {
		name, description, want string
	}{
		{"at the limit", strings.Repeat("d", 900-frame), strings.Repeat("d", 900-frame)},
		{"over the limit", strings.Repeat("d", 901-frame), strings.Repeat("d", 900-frame)},
		{"over what a store keeps", strings.Repeat("d", 5000), strings.Repeat("d", 900-frame)},
		// A quote takes two characters in JSON.
		{"escaped characters", strings.Repeat(`"`, 5000), strings.Repeat(`"`, (900-frame)/2)},
		// Counted as themselves, not as the escapes HTML would need.
		{"HTML characters", strings.Repeat("<", 5000), strings.Repeat("<", 900-frame)},
		// A character outside the basic plane takes two UTF-16 units and is
		// not cut in half.
		{"two units each", strings.Repeat("\U0001F4E6", 5000), strings.Repeat("\U0001F4E6", (900-frame)/2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, repo.Local)
			f.release("packages", "acme/Widget", "1.0.0", metadataOf(t, tc.description, gitURL))
			props, err := f.db.Items().Properties(t.Context(),
				f.stored("packages", "acme/Widget/Widget-1.0.0.zip").ID)
			if err != nil || len(props[swiftfmt.MetadataProperty]) != 1 {
				t.Fatalf("stored metadata: %v, %v", props, err)
			}
			if n := len(utf16.Encode([]rune(props[swiftfmt.MetadataProperty][0]))); n > 900 {
				t.Fatalf("stored %d characters of metadata", n)
			}
			rec := f.do(http.MethodGet, base+"acme/Widget/1.0.0", nil, "", "admin")
			var info struct {
				Metadata struct {
					Description    string   `json:"description"`
					RepositoryURLs []string `json:"repositoryURLs"`
				} `json:"metadata"`
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &info) != nil {
				t.Fatalf("release information: %d %s", rec.Code, rec.Body)
			}
			if info.Metadata.Description != tc.want || len(info.Metadata.RepositoryURLs) != 1 ||
				info.Metadata.RepositoryURLs[0] != gitURL {
				t.Fatalf("metadata %+v, want a description of %d bytes", info.Metadata, len(tc.want))
			}
		})
	}
}

// Metadata whose other members are too long is refused, and no release is
// stored; a description that leaves no room even for its name is left out.
func TestAccSwiftPublishRefusesMetadataThatIsTooLong(t *testing.T) {
	f := newFixture(t, repo.Local)
	const tooLong = "The 'metadata' part is longer than 900 characters"
	publish := func(metadata, detail string) int {
		t.Helper()
		body, contentType := multipartRelease(t,
			publishPart{name: "source-archive", body: archive(t, "Widget/")},
			publishPart{name: "metadata", body: []byte(metadata)})
		rec := f.do(http.MethodPut, base+"acme/Widget/1.0.0", body, contentType, "admin")
		if rec.Code == http.StatusBadRequest {
			wantTitledProblem(t, rec, http.StatusBadRequest, "Metadata too long", detail)
		}
		return rec.Code
	}
	long := strings.Repeat("u", 901)
	for name, metadata := range map[string]string{
		"with a description":     `{"description":"d","licenseURL":"` + long + `"}`,
		"without one":            `{"licenseURL":"` + long + `"}`,
		"one character too long": `{"licenseURL":"` + strings.Repeat("u", 900-len(`{"licenseURL":""}`)+1) + `"}`,
	} {
		if code := publish(metadata, tooLong+" even without its description"); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := publish(`{"description":["`+long+`"]}`, tooLong); code != http.StatusBadRequest {
		t.Errorf("a description that is no text: %d", code)
	}
	if _, err := f.db.Items().Get(t.Context(), "packages", false, "acme/Widget/Widget-1.0.0.zip"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused release was stored: %v", err)
	}
	// The number has more digits than a float64 keeps.
	const number = `{"build":12345678901234567890,"licenseURL":""}`
	full := `{"build":12345678901234567890,"licenseURL":"` + strings.Repeat("u", 900-len(number)) + `"`
	if code := publish(full+`,"description":"d"}`, ""); code != http.StatusCreated {
		t.Fatalf("members of 900 characters beside a description: %d", code)
	}
	props, err := f.db.Items().Properties(t.Context(), f.stored("packages", "acme/Widget/Widget-1.0.0.zip").ID)
	if err != nil || props[swiftfmt.MetadataProperty][0] != full+"}" {
		t.Fatalf("stored metadata: %v, %v", props, err)
	}
	info := f.do(http.MethodGet, base+"acme/Widget/1.0.0", nil, "", "admin")
	if info.Code != http.StatusOK || !strings.Contains(info.Body.String(), `"build":12345678901234567890`) {
		t.Fatalf("release information: %d %s", info.Code, info.Body)
	}
}
