package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// artifactSourceStub records what the four routes ask for, so a test can prove
// that the PROJECT and the ACTOR reaching the source are the claim's and not
// anything the request carried.
type artifactSourceStub struct {
	projectID objectids.ProjectID
	actorID   objectids.UserID
	bucket    string
	name      string
	prefix    string
	recursive bool
	content   []byte

	listRecords []RuntimeArtifactRecord
	readRecord  RuntimeArtifactContentRecord
	writeRecord RuntimeArtifactRecord
	// missing makes the delete find nothing to delete (#3381).
	missing bool
	err     error
	// systemBuckets are the project's system buckets (bucket_type 'system').
	systemBuckets []string
}

func (stub *artifactSourceStub) RuntimeBucketIsSystem(_ context.Context, _ objectids.ProjectID, bucket string) (bool, error) {
	for _, system := range stub.systemBuckets {
		if system == bucket {
			return true, nil
		}
	}
	return false, nil
}

func (stub *artifactSourceStub) ListRuntimeArtifacts(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, bucket string, prefix string, recursive bool, _ int32) ([]RuntimeArtifactRecord, bool, error) {
	stub.projectID, stub.actorID, stub.bucket = projectID, actorID, bucket
	stub.prefix, stub.recursive = prefix, recursive
	return stub.listRecords, false, stub.err
}

func (stub *artifactSourceStub) ReadRuntimeArtifact(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, bucket string, name string, _ int64) (RuntimeArtifactContentRecord, error) {
	stub.projectID, stub.actorID, stub.bucket, stub.name = projectID, actorID, bucket, name
	return stub.readRecord, stub.err
}

func (stub *artifactSourceStub) WriteRuntimeArtifact(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, bucket string, name string, content []byte) (RuntimeArtifactRecord, error) {
	stub.projectID, stub.actorID, stub.bucket, stub.name = projectID, actorID, bucket, name
	stub.content = content
	return stub.writeRecord, stub.err
}

func (stub *artifactSourceStub) DeleteRuntimeArtifact(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, bucket string, name string) (bool, error) {
	stub.projectID, stub.actorID, stub.bucket, stub.name = projectID, actorID, bucket, name
	return !stub.missing, stub.err
}

// The four RPCs are UNIMPLEMENTED, not merely refusing, where the service is
// not composed — a deployment with no Go object store keeps the honest old
// behaviour (the worker skips the family) instead of one that always fails.
func TestArtifactRoutesAreAbsentWithoutTheService(t *testing.T) {
	t.Parallel()

	server := newBuilderTestServerWithoutBuilders(t)
	for _, operation := range []string{"list", "read", "write", "delete"} {
		response := serve(server, builderRequest(t, "artifacts/"+operation, `{}`))
		require.Equal(t, codes.Unimplemented, response.Code, operation)
	}
}

// Every route takes the project and the actor from the CLAIM. The request
// below names a bucket and nothing else; a route that let a body choose the
// project would be a cross-tenant read on a shared listener.
func TestArtifactRoutesActOnTheClaimsProjectAndActor(t *testing.T) {
	t.Parallel()

	source := &artifactSourceStub{
		listRecords: []RuntimeArtifactRecord{{
			Name: "reports/one.txt", MediaType: "text/plain", ByteLength: 4,
			ModifiedAt: time.Date(2026, 9, 20, 10, 0, 0, 0, time.UTC),
		}},
		readRecord: RuntimeArtifactContentRecord{
			Name: "reports/one.txt", MediaType: "text/plain", ByteLength: 4, Content: []byte("data"),
		},
		writeRecord: RuntimeArtifactRecord{
			Name: "reports/one.txt", MediaType: "text/plain", ByteLength: 4,
		},
	}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)

	listed := artifactCall[RuntimeArtifactListContext](
		t, server, "list", `{"bucket":"agent-artifacts","prefix":"reports/","recursive":true}`,
	)
	require.Equal(t, RuntimeArtifactListSchemaVersion, listed.SchemaVersion)
	require.Equal(t, objectids.ProjectIDFromTestNumber(7), listed.ProjectID)
	require.Len(t, listed.Files, 1)
	require.Equal(t, "2026-09-20T10:00:00Z", listed.Files[0].ModifiedAt)
	require.Equal(t, objectids.UserIDFromTestNumber(11), source.actorID)
	require.True(t, source.recursive)

	read := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"reports/one.txt"}`,
	)
	require.Equal(t, RuntimeArtifactReadSchemaVersion, read.SchemaVersion)
	require.Equal(t, "data", read.Content)
	require.False(t, read.OverLimit)
	require.Equal(t, int64(maxRuntimeArtifactReadChars), read.MaxChars)

	written := artifactCall[RuntimeArtifactWriteContext](
		t, server, "write", `{"bucket":"agent-artifacts","name":"reports/one.txt","content":"data"}`,
	)
	require.Equal(t, RuntimeArtifactWriteSchemaVersion, written.SchemaVersion)
	require.Equal(t, []byte("data"), source.content)

	deleted := artifactCall[RuntimeArtifactDeleteContext](
		t, server, "delete", `{"bucket":"agent-artifacts","name":"reports/one.txt"}`,
	)
	require.Equal(t, RuntimeArtifactDeleteSchemaVersion, deleted.SchemaVersion)
	require.True(t, deleted.Deleted)
	require.Equal(t, objectids.ProjectIDFromTestNumber(7), source.projectID)
	require.Equal(t, objectids.UserIDFromTestNumber(11), source.actorID)
}

// A file past the agent-path cap comes back as a MEASUREMENT with a 200, not
// as an error and not as a prefix: the tool has to be able to tell the model
// the cap and the actual size, and a 422 would carry neither.
func TestArtifactReadRefusesOverTheCapWithoutTruncating(t *testing.T) {
	t.Parallel()

	content := strings.Repeat("x", maxRuntimeArtifactReadChars+10)
	source := &artifactSourceStub{readRecord: RuntimeArtifactContentRecord{
		Name: "big.txt", MediaType: "text/plain", ByteLength: int64(len(content)),
		Content: []byte(content),
	}}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)

	read := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"big.txt"}`,
	)
	require.True(t, read.OverLimit)
	require.Empty(t, read.Content)
	require.Equal(t, int64(len(content)), read.CharLength)
	require.Equal(t, int64(maxRuntimeArtifactReadChars), read.MaxChars)
	require.Positive(t, read.TotalLines)
}

// #3374: a line range is cut BEFORE the cap is applied, so three lines of a
// file far past the cap are served; the measurement stays the whole file's.
// A slice that is itself over the cap is still refused, and a whole-file read
// of the same file is refused as before.
func TestArtifactReadAppliesTheCapToTheRequestedLineRange(t *testing.T) {
	t.Parallel()

	var builder strings.Builder
	builder.WriteString("First: marker\n")
	for line := 2; line <= 7_500; line++ {
		builder.WriteString("line ")
		builder.WriteString(strings.Repeat("0", 5-len(strconv.Itoa(line))) + strconv.Itoa(line))
		builder.WriteString(" of the file padding padding\n")
	}
	content := builder.String()
	require.Greater(t, len(content), maxRuntimeArtifactReadChars)
	source := &artifactSourceStub{readRecord: RuntimeArtifactContentRecord{
		Name: "qa5-xlarge.txt", MediaType: "text/plain", ByteLength: int64(len(content)),
		Content: []byte(content),
	}}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)

	ranged := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"qa5-xlarge.txt","start_line":1,"end_line":3}`,
	)
	require.False(t, ranged.OverLimit)
	require.Equal(t,
		"First: marker\nline 00002 of the file padding padding\nline 00003 of the file padding padding\n",
		ranged.Content,
	)
	require.Equal(t, int64(len(content)), ranged.CharLength, "the whole file's measurement")
	require.Equal(t, int64(7_500), ranged.TotalLines)

	// A start past the last line selects nothing: empty and NOT over the cap.
	empty := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"qa5-xlarge.txt","start_line":9000}`,
	)
	require.False(t, empty.OverLimit)
	require.Empty(t, empty.Content)

	// A slice that is itself over the cap is refused, never truncated.
	wide := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"qa5-xlarge.txt","start_line":1,"end_line":7000}`,
	)
	require.True(t, wide.OverLimit)
	require.Empty(t, wide.Content)

	whole := artifactCall[RuntimeArtifactReadContext](
		t, server, "read", `{"bucket":"agent-artifacts","name":"qa5-xlarge.txt"}`,
	)
	require.True(t, whole.OverLimit)
	require.Empty(t, whole.Content)
}

func TestArtifactLineRangeIsOneIndexedAndInclusive(t *testing.T) {
	t.Parallel()

	at := func(value int64) *int64 { return &value }
	require.Equal(t, "b\nc", artifactLineRange("a\nb\nc", at(2), nil))
	require.Equal(t, "a\n", artifactLineRange("a\nb\nc", nil, at(1)))
	require.Equal(t, "c", artifactLineRange("a\nb\nc", at(3), at(9)))
	require.Empty(t, artifactLineRange("a\nb\nc", at(3), at(2)))
	require.Empty(t, artifactLineRange("a\nb\nc", at(4), nil))
	require.Equal(t, "b\n", artifactLineRange("a\nb\n", at(2), nil))
	require.Empty(t, artifactLineRange("a\nb\n", at(3), nil))
	// The count matches what a range can select.
	require.Equal(t, int64(2), artifactLineCount("a\nb\n"))
	require.Equal(t, int64(2), artifactLineCount("a\nb"))
	require.Equal(t, int64(1), artifactLineCount("one line"))
}

// #3381 (owner decision: deletes stay idempotent): deleting a name that
// matches no file still succeeds, but says `deleted: false`, so the tool can
// tell the model the file does not exist.
func TestArtifactDeleteReportsWhenThereWasNothingToDelete(t *testing.T) {
	t.Parallel()

	source := &artifactSourceStub{missing: true}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
	deleted := artifactCall[RuntimeArtifactDeleteContext](
		t, server, "delete", `{"bucket":"agent-artifacts","name":"qa5-ghost.txt"}`,
	)
	require.Equal(t, RuntimeArtifactDeleteSchemaVersion, deleted.SchemaVersion)
	require.Equal(t, "qa5-ghost.txt", deleted.Name)
	require.False(t, deleted.Deleted)
}

// A refused BUCKET is a 403 and a missing object a 404, on every route. The
// worker turns the first into "you may not touch that bucket" and the second
// into "that file is not there", which are different sentences for the model.
func TestArtifactRoutesMapTheSourceTaxonomy(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name   string
		err    error
		status codes.Code
	}{
		{"refused bucket", ErrContentUnauthorized, codes.PermissionDenied},
		{"missing object", ErrContentNotFound, codes.NotFound},
		{"unreadable object", ErrContentRejected, codes.FailedPrecondition},
		{"broken dependency", errors.New("boom"), codes.Unavailable},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			server := newArtifactTestServer(
				t, builderAuthorizerForProject(7), &artifactSourceStub{err: testCase.err},
			)
			response := serve(server, builderRequest(
				t, "artifacts/read", `{"bucket":"agent-artifacts","name":"one.txt"}`,
			))
			require.Equal(t, testCase.status, response.Code)
		})
	}
}

// The write cap is enforced before anything is stored, and an unknown key
// fails loudly rather than being ignored — the same `DisallowUnknownFields`
// contract the builder writes have, so a version skew cannot half-apply.
func TestArtifactWriteRefusesOversizedAndUnknownBodies(t *testing.T) {
	t.Parallel()

	source := &artifactSourceStub{}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)

	oversized := `{"bucket":"agent-artifacts","name":"big.txt","content":"` +
		strings.Repeat("x", maxRuntimeArtifactWriteChars+16) + `"}`
	response := serve(server, builderRequest(t, "artifacts/write", oversized))
	require.Equal(t, codes.FailedPrecondition, response.Code)

	response = serve(server, builderRequest(
		t, "artifacts/write", `{"bucket":"b","name":"n","content":"c","project_id":9}`,
	))
	require.Equal(t, codes.InvalidArgument, response.Code)

	require.Zero(t, source.projectID, "a refused body must not reach the artifact plane")
}

func newArtifactTestServer(
	t *testing.T,
	authorizer AgentRuntimeContextAuthorizer,
	source RuntimeArtifactSource,
) *ContentServer {
	t.Helper()
	artifacts, err := NewRuntimeArtifactObjectService(authorizer, source)
	require.NoError(t, err)
	return newBuilderTestServerWithoutBuilders(t).WithRuntimeArtifacts(artifacts)
}

func artifactCall[T any](t *testing.T, server *ContentServer, operation, body string) T {
	t.Helper()
	response := serve(server, builderRequest(t, "artifacts/"+operation, body))
	require.Equal(t, codes.OK, response.Code, string(response.Body))
	var decoded T
	require.NoError(t, json.Unmarshal(response.Body, &decoded))
	return decoded
}

// attachmentArtifactSourceStub also lists a conversation's attachments.
type attachmentArtifactSourceStub struct {
	artifactSourceStub
	policyBucket string
	records      []RuntimeArtifactRecord
	truncated    bool
	limit        int32
	listed       int
}

func (stub *attachmentArtifactSourceStub) AttachmentBucket(context.Context, objectids.ProjectID) (string, error) {
	return stub.policyBucket, nil
}

func (stub *attachmentArtifactSourceStub) ListAttachmentsNewestFirst(_ context.Context, projectID objectids.ProjectID, actorID objectids.UserID, bucket string, prefix string, limit int32) ([]RuntimeArtifactRecord, bool, error) {
	stub.projectID, stub.actorID, stub.bucket, stub.prefix, stub.limit = projectID, actorID, bucket, prefix, limit
	stub.listed++
	return stub.records, stub.truncated, nil
}

// An empty bucket is the conversation attachment listing: the project's
// attachment bucket (its policy, else the one default), the CLAIM's own
// conversation as the prefix whatever the request says (so a numeric id or a
// malformed one cannot send the worker to an empty listing), and an answer that
// names the bucket used.
func TestArtifactListWithoutABucketListsTheClaimsConversationInTheProjectsBucket(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ policy, want string }{
		{"team-files", "team-files"},
		{"", DefaultAttachmentBucket},
	} {
		source := &attachmentArtifactSourceStub{policyBucket: tc.policy}
		server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
		listed := artifactCall[RuntimeArtifactListContext](
			t, server, "list", `{"bucket":"","prefix":"42/","recursive":true,"limit":500}`,
		)
		require.Equal(t, tc.want, listed.Bucket)
		require.Equal(t, tc.want, source.bucket)
		require.Equal(t, "5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/", source.prefix,
			"the claim's conversation, not the request's prefix")
		require.Equal(t, objectids.ProjectIDFromTestNumber(7), source.projectID)
		require.Equal(t, objectids.UserIDFromTestNumber(11), source.actorID)
		require.Equal(t, int32(500), source.limit)
	}
}

// A project that has never had an upload has no attachment bucket yet: that is
// an empty listing, not a refusal.
func TestArtifactListOfAFreshProjectIsEmptyNotRefused(t *testing.T) {
	t.Parallel()

	source := &attachmentArtifactSourceStub{} // no records: the source found no bucket
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
	listed := artifactCall[RuntimeArtifactListContext](
		t, server, "list", `{"bucket":"","prefix":"","recursive":false,"limit":500}`,
	)
	require.Empty(t, listed.Files)
	require.False(t, listed.Truncated)
	require.Equal(t, DefaultAttachmentBucket, listed.Bucket)
}

// The order the source returns (newest upload first) is the order served, and
// the truncated flag it sets reaches the worker.
func TestArtifactListKeepsTheSourcesNewestFirstOrderAndTruncatedFlag(t *testing.T) {
	t.Parallel()

	source := &attachmentArtifactSourceStub{
		records: []RuntimeArtifactRecord{
			{Name: "c/new.txt", ByteLength: 1, ModifiedAt: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)},
			{Name: "c/old.txt", ByteLength: 1, ModifiedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
		},
		truncated: true,
	}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
	listed := artifactCall[RuntimeArtifactListContext](
		t, server, "list", `{"bucket":"","prefix":"","recursive":false,"limit":500}`,
	)
	require.Equal(t, []string{"c/new.txt", "c/old.txt"}, []string{listed.Files[0].Name, listed.Files[1].Name})
	require.True(t, listed.Truncated)
}

// A source that cannot list attachments refuses a bucketless listing rather
// than guessing a name, and a bucketless READ is never resolved at all.
func TestArtifactListWithoutABucketIsRefusedWhenTheSourceCannotResolveIt(t *testing.T) {
	t.Parallel()

	server := newArtifactTestServer(t, builderAuthorizerForProject(7), &artifactSourceStub{})
	for _, call := range []struct{ operation, body string }{
		{"list", `{"bucket":"","prefix":"conv/"}`},
		{"read", `{"bucket":"","name":"conv/a.txt"}`},
	} {
		response := serve(server, builderRequest(t, "artifacts/"+call.operation, call.body))
		require.NotEqual(t, codes.OK, response.Code, call.operation)
	}
}

// bucket_only asks for the bucket name alone: resolved exactly like the
// conversation listing (policy, else the default; the claim must carry a
// canonical conversation), but nothing is listed, so no keys are read or
// ordered, and a named bucket ignores it.
func TestArtifactListBucketOnlyResolvesTheBucketWithoutListing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ policy, want string }{
		{"team-files", "team-files"},
		{"", DefaultAttachmentBucket},
	} {
		source := &attachmentArtifactSourceStub{
			policyBucket: tc.policy,
			records:      []RuntimeArtifactRecord{{Name: "5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/a.csv"}},
		}
		server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
		listed := artifactCall[RuntimeArtifactListContext](
			t, server, "list", `{"bucket":"","prefix":"","recursive":false,"limit":1,"bucket_only":true}`,
		)
		require.Equal(t, tc.want, listed.Bucket)
		require.Equal(t, objectids.ProjectIDFromTestNumber(7), listed.ProjectID)
		require.Empty(t, listed.Files)
		require.False(t, listed.Truncated)
		require.Zero(t, source.listed, "no listing is read for a bucket-only answer")
	}

	// Without the flag the same request still lists.
	source := &attachmentArtifactSourceStub{
		records: []RuntimeArtifactRecord{{Name: "5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/a.csv"}},
	}
	server := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
	listed := artifactCall[RuntimeArtifactListContext](
		t, server, "list", `{"bucket":"","prefix":"","recursive":false,"limit":1}`,
	)
	require.Len(t, listed.Files, 1)
	require.Equal(t, 1, source.listed)

	// A named bucket ignores bucket_only: it is an ordinary listing there.
	named := &artifactSourceStub{}
	server = newArtifactTestServer(t, builderAuthorizerForProject(7), named)
	_ = artifactCall[RuntimeArtifactListContext](
		t, server, "list", `{"bucket":"reports","prefix":"","recursive":false,"limit":5,"bucket_only":true}`,
	)
	require.Equal(t, "reports", named.bucket)
}

// splitArtifactAuthorizer answers the agent check and the read check from
// different stubs, so a test can tell which one each route consulted.
type splitArtifactAuthorizer struct {
	agent func(context.Context, ContentClaim) (RuntimeContextAuthorization, error)
	read  func(context.Context, ContentClaim) (RuntimeContextAuthorization, error)
}

func (a splitArtifactAuthorizer) AuthorizeAgentRuntimeContext(
	ctx context.Context, claim ContentClaim,
) (RuntimeContextAuthorization, error) {
	return a.agent(ctx, claim)
}

func (a splitArtifactAuthorizer) AuthorizeArtifactReadRuntimeContext(
	ctx context.Context, claim ContentClaim,
) (RuntimeContextAuthorization, error) {
	return a.read(ctx, claim)
}

// Live 4.45.0 (D4): an artifact toolkit's `read_file` / `list_files` test
// call is a `toolkit.call_tool.v1` claim, which the agent-scoped authorizer
// refuses. The two READ routes now ask the read authorizer (which admits a
// user's tool run); write and delete still ask the agent one, so the direct
// path can never reach an artifact write through them.
func TestArtifactReadsAdmitAToolRunAndWritesStayAgentOnly(t *testing.T) {
	t.Parallel()

	toolRun := func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: "00000000-0000-0000-0000-000000000011"}, nil
	}
	refused := func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	source := &artifactSourceStub{
		listRecords: []RuntimeArtifactRecord{{Name: "one.txt", MediaType: "text/plain", ByteLength: 4}},
		readRecord: RuntimeArtifactContentRecord{
			Name: "one.txt", MediaType: "text/plain", ByteLength: 4, Content: []byte("data"),
		},
	}
	server := newArtifactTestServer(t, splitArtifactAuthorizer{agent: refused, read: toolRun}, source)

	listed := artifactCall[RuntimeArtifactListContext](t, server, "list", `{"bucket":"agent-artifacts"}`)
	require.Len(t, listed.Files, 1)
	read := artifactCall[RuntimeArtifactReadContext](t, server, "read", `{"bucket":"agent-artifacts","name":"one.txt"}`)
	require.Equal(t, "data", read.Content)
	require.Equal(t, objectids.ProjectIDFromTestNumber(7), source.projectID)
	require.Equal(t, objectids.UserIDFromTestNumber(11), source.actorID, "the run's own user, through the bucket access list")

	for operation, body := range map[string]string{
		"write":  `{"bucket":"agent-artifacts","name":"one.txt","content":"x"}`,
		"delete": `{"bucket":"agent-artifacts","name":"one.txt"}`,
	} {
		response := serve(server, builderRequest(t, "artifacts/"+operation, body))
		require.Equal(t, codes.PermissionDenied, response.Code, operation)
	}
}

// Review S1: a system bucket (the chat attachment bucket, the index result
// bucket) is not reachable BY NAME. The one exception is a read of the
// claim's own conversation's attachment, by the path the model is shown;
// listing attachments goes through the bucketless conversation route, which
// still works.
func TestArtifactRoutesRefuseSystemBucketsByName(t *testing.T) {
	t.Parallel()

	const conversation = "5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1"
	source := &attachmentArtifactSourceStub{
		artifactSourceStub: artifactSourceStub{
			systemBuckets: []string{DefaultAttachmentBucket, "index-artifacts", "reports"},
			readRecord: RuntimeArtifactContentRecord{
				Name: conversation + "/notes.txt", MediaType: "text/plain", ByteLength: 4, Content: []byte("data"),
			},
		},
		records: []RuntimeArtifactRecord{{Name: conversation + "/notes.txt", ByteLength: 4}},
	}
	agent := newArtifactTestServer(t, builderAuthorizerForProject(7), source)
	status := func(server *ContentServer, operation, body string) codes.Code {
		response := serve(server, builderRequest(t, "artifacts/"+operation, body))
		return response.Code
	}

	// The turn's own attachment, by its path: served.
	read := artifactCall[RuntimeArtifactReadContext](t, agent, "read",
		`{"bucket":"`+DefaultAttachmentBucket+`","name":"`+conversation+`/notes.txt"}`)
	require.Equal(t, "data", read.Content)
	// The conversation route still lists the turn's attachments.
	listed := artifactCall[RuntimeArtifactListContext](t, agent, "list", `{"bucket":""}`)
	require.Len(t, listed.Files, 1)
	// Review round 2: a named listing scoped to the turn's own conversation
	// (get_file_metadata on an attachment filepath) is served, as a file
	// under it or the conversation prefix itself.
	for _, prefix := range []string{conversation + "/notes.txt", conversation + "/"} {
		artifactCall[RuntimeArtifactListContext](t, agent, "list",
			`{"bucket":"`+DefaultAttachmentBucket+`","prefix":"`+prefix+`"}`)
	}

	for _, refused := range []struct{ operation, body string }{
		{"list", `{"bucket":"` + DefaultAttachmentBucket + `"}`},
		{"list", `{"bucket":"` + DefaultAttachmentBucket + `","prefix":"0f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/"}`},
		{"list", `{"bucket":"` + DefaultAttachmentBucket + `","prefix":"` + conversation + `"}`},
		{"read", `{"bucket":"` + DefaultAttachmentBucket + `","name":"0f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/notes.txt"}`},
		{"read", `{"bucket":"index-artifacts","name":"` + conversation + `/notes.txt"}`},
		{"write", `{"bucket":"` + DefaultAttachmentBucket + `","name":"` + conversation + `/x.txt","content":"x"}`},
		{"delete", `{"bucket":"` + DefaultAttachmentBucket + `","name":"` + conversation + `/notes.txt"}`},
	} {
		require.Equal(t, codes.PermissionDenied, status(agent, refused.operation, refused.body), refused)
	}

	// A test-tool claim carries no conversation: no system bucket at all.
	toolRun := func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: "00000000-0000-0000-0000-000000000011"}, nil
	}
	refused := func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	tool := newArtifactTestServer(t, splitArtifactAuthorizer{agent: refused, read: toolRun}, source)
	for _, body := range []struct{ operation, body string }{
		{"read", `{"bucket":"` + DefaultAttachmentBucket + `","name":"` + conversation + `/notes.txt"}`},
		{"list", `{"bucket":"` + DefaultAttachmentBucket + `"}`},
		{"read", `{"bucket":"index-artifacts","name":"x.json"}`},
	} {
		require.Equal(t, codes.PermissionDenied, status(tool, body.operation, body.body), body)
	}

	// Review round 3 (owner decision): a provisioned `reports` system bucket
	// is the per-bucket access list's, for an agent turn and a tool run alike.
	for _, server := range []*ContentServer{agent, tool} {
		require.Equal(t, codes.OK, status(server, "read", `{"bucket":"reports","name":"`+conversation+`/notes.txt"}`))
		require.Equal(t, codes.OK, status(server, "list", `{"bucket":"reports"}`))
	}
	require.Equal(t, codes.OK, status(agent, "write", `{"bucket":"reports","name":"q3.txt","content":"x"}`))
}

// The source stubs implement the optional interfaces the service asks for by
// type assertion; a drifted signature would turn the route off silently.
var (
	_ RuntimeSystemBucketSource = (*artifactSourceStub)(nil)
	_ AttachmentListingSource   = (*attachmentArtifactSourceStub)(nil)
)
