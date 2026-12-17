package api

import (
	"net/url"
	"slices"
	"strings"

	"github.com/mozilla-ai/mcpd/internal/domain"
)

// serversSegment is the path segment that precedes a server name on every route that names one.
const serversSegment = "servers"

// CanonicalPath returns escapedPath in the one spelling the API resolves it to, and reports whether
// the API resolves it at all.
//
// Several spellings reach one route, because a trailing slash is ignored and a server name is matched
// by its key rather than by the case it is given in. The canonical spelling carries no trailing slash
// and names a configured server as it was configured.
//
// The path is read and returned escaped, because percent-encoding is what holds a separator inside one
// segment rather than between two. A fixed segment is matched escaped and a name is matched decoded,
// which is how the router and the handler respectively read them.
//
// NOTE: A segment that does not decode, or that decodes to a name with surrounding whitespace, is
// reported as unresolved rather than repaired, so a name is never read as one a caller did not write.
//
// NOTE: A server name matching no entry in configured is kept as it was given.
func CanonicalPath(escapedPath string, configured []domain.ServerName) (string, bool) {
	if len(escapedPath) > 1 {
		escapedPath = strings.TrimSuffix(escapedPath, "/")
	}

	segments := strings.Split(escapedPath, "/")

	decoded := make([]string, len(segments))
	for i, segment := range segments {
		name, err := url.PathUnescape(segment)
		if err != nil || name != strings.TrimSpace(name) {
			return "", false
		}

		decoded[i] = name
	}

	if i := slices.Index(segments, serversSegment); i >= 0 && i+1 < len(segments) {
		if name, ok := configuredServerName(domain.ServerName(decoded[i+1]), configured); ok {
			segments[i+1] = url.PathEscape(name.String())
		}
	}

	return strings.Join(segments, "/"), true
}

// configuredServerName returns the spelling of name held in configured, and reports whether configured
// holds it.
func configuredServerName(
	name domain.ServerName,
	configured []domain.ServerName,
) (domain.ServerName, bool) {
	key := name.Key()

	i := slices.IndexFunc(configured, func(candidate domain.ServerName) bool {
		return candidate.Key() == key
	})
	if i < 0 {
		return "", false
	}

	return configured[i], true
}
