package acquire

import (
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

//go:embed tags.json
var tagData []byte
var fallbackPins map[string]string

func init() {
	if err := json.Unmarshal(tagData, &fallbackPins); err != nil {
		panic(err)
	}
	for _, id := range fallbackPins {
		if !imageID.MatchString(id) {
			panic("invalid image digest")
		}
	}
}

var officialTag = regexp.MustCompile(`^library/([a-z0-9][a-z0-9_-]*):([a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})$`)

func normalizedTag(ref string) string {
	ref = strings.TrimPrefix(ref, "docker.io/")
	if !strings.Contains(ref, "/") {
		ref = "library/" + ref
	}
	if !strings.Contains(ref, ":") {
		ref += ":latest"
	}
	return ref
}
func Mirrorable(ref string) bool {
	name := normalizedTag(ref)
	return fallbackPins[name] != "" || officialTag.MatchString(name)
}

// Resolve mutable public tags through Docker Hub's independent HTTPS metadata
// endpoint. Never take a tag-to-digest mapping from an untrusted pull-through cache.
func tagPin(ctx context.Context, ref string) string {
	name := normalizedTag(ref)
	id := fallbackPins[name]
	if m := officialTag.FindStringSubmatch(name); m != nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://hub.docker.com/v2/repositories/library/"+m[1]+"/tags/"+m[2], nil)
		if res, err := http.DefaultClient.Do(req); err == nil {
			defer res.Body.Close()
			var row struct{ Digest string }
			if res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&row) == nil && imageID.MatchString(row.Digest) {
				id = row.Digest
			}
		}
	}
	if id == "" {
		return ""
	}
	return name[:strings.LastIndex(name, ":")] + "@" + id
}
