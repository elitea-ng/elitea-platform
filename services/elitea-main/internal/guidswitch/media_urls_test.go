package guidswitch

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func mediaResolver(known map[string]string) func(string) (string, bool, error) {
	return func(number string) (string, bool, error) {
		guid, ok := known[number]
		return guid, ok, nil
	}
}

func TestRewriteMediaURLsNamesTheProjectByItsGUID(t *testing.T) {
	const sha = "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
	known := map[string]string{"7": "0a0b0c0d-0000-4000-8000-000000000007", "8": "0a0b0c0d-0000-4000-8000-000000000008"}
	for name, c := range map[string]struct {
		in, want        string
		rewritten, kept int
	}{
		"a media file in a JSON string": {
			`{"url":"/api/v2/agent_media/7/` + sha + `.png"}`,
			`{"url":"/api/v2/agent_media/0a0b0c0d-0000-4000-8000-000000000007/` + sha + `.png"}`, 1, 0},
		"a bucket at the end of the text": {
			`see /api/v2/artifacts/buckets/8`, `see /api/v2/artifacts/buckets/0a0b0c0d-0000-4000-8000-000000000008`, 1, 0},
		"an object with a query": {
			`/api/v2/artifacts/objects/7?download=1`, `/api/v2/artifacts/objects/0a0b0c0d-0000-4000-8000-000000000007?download=1`, 1, 0},
		"a link in markdown text": {
			`![x](/api/v2/artifacts/objects/7/bucket/a.png) and [y](/api/v2/artifacts/objects/8/bucket/b.png)`,
			`![x](/api/v2/artifacts/objects/0a0b0c0d-0000-4000-8000-000000000007/bucket/a.png) and [y](/api/v2/artifacts/objects/0a0b0c0d-0000-4000-8000-000000000008/bucket/b.png)`, 2, 0},
		"a project that is gone stays and is counted": {
			`/api/v2/agent_media/99/` + sha + `.png`, `/api/v2/agent_media/99/` + sha + `.png`, 0, 1},
		"a GUID is not a number": {
			`/api/v2/agent_media/0a0b0c0d-0000-4000-8000-000000000007/` + sha + `.png`, `/api/v2/agent_media/0a0b0c0d-0000-4000-8000-000000000007/` + sha + `.png`, 0, 0},
		"digits that go on are no project": {
			`/api/v2/agent_media/7abc/x.png`, `/api/v2/agent_media/7abc/x.png`, 0, 0},
		"another path is left alone": {
			`/api/v2/executions/7/run`, `/api/v2/executions/7/run`, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			out, rewritten, kept, err := rewriteMediaURLs(c.in, mediaResolver(known))
			require.NoError(t, err)
			require.Equal(t, c.want, out)
			require.Equal(t, c.rewritten, rewritten)
			require.Equal(t, c.kept, kept)
			// A second pass changes nothing: the step can run again.
			again, more, _, err := rewriteMediaURLs(out, mediaResolver(known))
			require.NoError(t, err)
			require.Equal(t, out, again)
			require.Zero(t, more)
		})
	}
}

func TestRewriteMediaURLsReportsAFailedLookup(t *testing.T) {
	_, _, _, err := rewriteMediaURLs(`/api/v2/agent_media/7/x.png`, func(string) (string, bool, error) {
		return "", false, errors.New("the map is not readable")
	})
	require.ErrorContains(t, err, "the map is not readable")
}
