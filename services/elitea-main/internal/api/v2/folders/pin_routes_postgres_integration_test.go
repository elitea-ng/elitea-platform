package folders_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// The server injects a test identity, then uses the public handlers and project gate.
// PostgreSQL remains the authority for project membership and private chat access.
func newPinRouteServer(t *testing.T, pool *pgxpool.Pool) *httptest.Server {
	t.Helper()
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.ContextWithUser(r.Context(), auth.User{ID: r.Header.Get("X-Test-Actor")})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Mount("/api/v2/social", social.NewHandler(pool).Routes())
	router.Group(func(r chi.Router) {
		r.Use(apimw.RequireProjectAccess(pool))
		core := eliteacore.NewHandler(pool)
		r.Post("/api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}", core.Pin)
		r.Delete("/api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}", core.Unpin)
		r.Route("/api/v2/projects/{projectID}/folders", func(r chi.Router) {
			r.Mount("/", folders.NewHandler(&mockFolderRepo{}).WithPool(pool).Routes())
		})
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func pinRouteRequest(t *testing.T, server *httptest.Server, method, route, actor string, status int, result any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, server.URL+route, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Actor", actor)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if response.StatusCode != status {
		var body any
		_ = json.NewDecoder(response.Body).Decode(&body)
		t.Fatalf("%s %s as %s: status=%d body=%v, want %d", method, route, actor, response.StatusCode, body, status)
	}
	if result != nil {
		if err := json.NewDecoder(response.Body).Decode(result); err != nil {
			t.Fatal(err)
		}
	}
}

func assertPinRow(t *testing.T, pool *pgxpool.Pool, conversationID objectids.ConversationID, count int, lastPinner objectids.UserID) string {
	t.Helper()
	var gotCount int
	var gotID string
	var gotPinner objectids.UserID
	err := pool.QueryRow(t.Context(), `SELECT count(*), COALESCE(min(id::text),''), COALESCE((array_agg(user_id))[1], '00000000-0000-0000-0000-000000000000'::uuid)
	 FROM centry.social_pins WHERE entity='conversation' AND project_id=$2 AND entity_id=$1`, conversationID, pinnedProject).
		Scan(&gotCount, &gotID, &gotPinner)
	if err != nil {
		t.Fatal(err)
	}
	if gotCount != count || gotPinner != lastPinner {
		t.Fatalf("pin rows=%d last pinner=%s, want rows=%d last pinner=%s", gotCount, gotPinner, count, lastPinner)
	}
	return gotID
}

func assertHTTPPinned(t *testing.T, server *httptest.Server, actor string, conversationID objectids.ConversationID) {
	t.Helper()
	var listing groupedListing
	pinRouteRequest(t, server, http.MethodGet, "/api/v2/projects/"+pinnedProjectPath+"/folders/?grouped=true", actor, http.StatusOK, &listing)
	if conversationID.IsZero() {
		if len(listing.Pinned.Conversations) != 0 {
			t.Fatalf("reader %s sees pins %v, want none", actor, listing.Pinned.Conversations)
		}
		return
	}
	if len(listing.Pinned.Conversations) != 1 || listing.Pinned.Conversations[0].ID != conversationID {
		t.Fatalf("reader %s sees pins %v, want exactly %s", actor, listing.Pinned.Conversations, conversationID)
	}
	for _, group := range listing.DateGroups {
		for _, conversation := range group.Conversations {
			if conversation.ID == conversationID {
				t.Fatal("the pinned conversation also appears in a date group")
			}
		}
	}
}

func TestPublicPinRoutesShareCanonicalRowsAndEnforceChatAuthority(t *testing.T) {
	for _, family := range []string{"social", "elitea_core"} {
		t.Run(family, func(t *testing.T) {
			pool := newPinnedListingPool(t)
			conversation := seedPinnedListingConversation(t, pool, "shared pin", true)
			server := newPinRouteServer(t, pool)
			route := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedProject, conversation)
			if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.chat_conversations SET meta='{"is_pinned":true}' WHERE id=$1`, conversation); err != nil {
				t.Fatal(err)
			}
			// Conversation metadata is not a second pin authority.
			assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000007", objectids.ConversationID{})
			var action struct {
				OK bool `json:"ok"`
			}
			pinRouteRequest(t, server, http.MethodPost, route, "00000000-0000-0000-0000-000000000007", http.StatusOK, &action)
			if !action.OK {
				t.Fatal("the pin did not report success")
			}
			pinID := assertPinRow(t, pool, conversation, 1, objectids.UserIDFromTestNumber(7))
			for _, actor := range []string{"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000008"} {
				pinRouteRequest(t, server, http.MethodPost, route, actor, http.StatusOK, &action)
				if id := assertPinRow(t, pool, conversation, 1, mustPinActor(t, actor)); id != pinID {
					t.Fatal("a repeat pin changed the canonical row identity")
				}
				assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000007", conversation)
				assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000008", conversation)
			}
			// Actor 7 can remove the shared pin last written by actor 8.
			for repeat := 0; repeat < 2; repeat++ {
				pinRouteRequest(t, server, http.MethodDelete, route, "00000000-0000-0000-0000-000000000007", http.StatusOK, &action)
				assertPinRow(t, pool, conversation, 0, objectids.UserID{})
				assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000007", objectids.ConversationID{})
				assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000008", objectids.ConversationID{})
			}

			// A private chat is still inaccessible to another project member.
			if _, err := pool.Exec(t.Context(), `DELETE FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id=$1 AND participant_id='00000000-0000-0000-0000-000000000008'`, conversation); err != nil {
				t.Fatal(err)
			}
			pinRouteRequest(t, server, http.MethodPost, route, "00000000-0000-0000-0000-000000000007", http.StatusOK, nil)
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				pinRouteRequest(t, server, method, route, "00000000-0000-0000-0000-000000000008", http.StatusNotFound, nil)
				assertPinRow(t, pool, conversation, 1, objectids.UserIDFromTestNumber(7))
				assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000008", objectids.ConversationID{})
				crossProject := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedOtherProject, conversation)
				pinRouteRequest(t, server, method, crossProject, "00000000-0000-0000-0000-000000000007", http.StatusForbidden, nil)
				assertPinRow(t, pool, conversation, 1, objectids.UserIDFromTestNumber(7))
			}

			// An id that is no GUID of a chat (a number, upper case, text, the
			// nil GUID) names no chat: the answer of a GUID nobody has, 404, in a
			// project the caller belongs to (ADR-0068, decision 14.4).
			unknownIDs := []string{"0", "-1", "01", "2147483648", "not-an-id", objectids.ConversationID{}.String(), objectids.ConversationIDFromTestNumber(2147483647).String()}
			if upper := strings.ToUpper(conversation.String()); upper != conversation.String() {
				unknownIDs = append(unknownIDs, upper)
			}
			for _, entityID := range unknownIDs {
				for _, method := range []string{http.MethodPost, http.MethodDelete} {
					invalid := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedProject, entityID)
					pinRouteRequest(t, server, method, invalid, "00000000-0000-0000-0000-000000000007", http.StatusNotFound, nil)
				}
			}
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				unknown := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/unknown/%s", family, pinnedProject, conversation)
				pinRouteRequest(t, server, method, unknown, "00000000-0000-0000-0000-000000000007", http.StatusBadRequest, nil)
				// A project id that is no GUID of a project is a project nobody has:
				// the gate refuses the caller as it refuses any non-member.
				alias := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/01/conversation/%s", family, conversation)
				pinRouteRequest(t, server, method, alias, "00000000-0000-0000-0000-000000000007", http.StatusForbidden, nil)
			}
			assertPinRow(t, pool, conversation, 1, objectids.UserIDFromTestNumber(7))

			// Equal entity IDs in two tenants must remain separate shared pins.
			other2 := dbtest.On(pool)
			other2.SeedChat(t, pinnedOtherProject, dbtest.ChatSeed{ID: conversation, Name: "other tenant", AuthorID: objectids.UserIDFromTestNumber(9)})
			other2.Exec(t, `INSERT INTO `+other2.Schema(pinnedOtherProject)+`.chat_participants (id, entity_name, entity_meta) VALUES ('00000000-0000-0000-0000-000000000009', 'user', '{"id":"00000000-0000-0000-0000-000000000009"}')`)
			other2.Exec(t, `INSERT INTO `+other2.Schema(pinnedOtherProject)+`.chat_participant_mapping (conversation_id, participant_id, created_at) VALUES ($1, '00000000-0000-0000-0000-000000000009', now() AT TIME ZONE 'UTC')`, conversation)
			other := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedOtherProject, conversation)
			pinRouteRequest(t, server, http.MethodPost, other, "00000000-0000-0000-0000-000000000009", http.StatusOK, nil)
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				pinRouteRequest(t, server, method, route, "00000000-0000-0000-0000-000000000009", http.StatusForbidden, nil)
			}
			pinRouteRequest(t, server, http.MethodDelete, route, "00000000-0000-0000-0000-000000000007", http.StatusOK, nil)
			assertPinRow(t, pool, conversation, 0, objectids.UserID{})
			var lastPinner objectids.UserID
			if err := pool.QueryRow(t.Context(), `SELECT user_id FROM centry.social_pins WHERE entity='conversation' AND project_id=$2 AND entity_id=$1`, conversation, pinnedOtherProject).Scan(&lastPinner); err != nil || lastPinner != objectids.UserIDFromTestNumber(9) {
				t.Fatalf("other project's pin: last pinner=%s error=%v", lastPinner, err)
			}
			pinRouteRequest(t, server, http.MethodDelete, other, "00000000-0000-0000-0000-000000000009", http.StatusOK, nil)
		})
	}
}

func mustPinActor(t *testing.T, actor string) objectids.UserID {
	t.Helper()
	id, err := objectids.ParseUserID(actor)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPublicPinRoutesReportStorageFailure(t *testing.T) {
	pool := newPinnedListingPool(t)
	conversation := seedPinnedListingConversation(t, pool, "storage failure", true)
	server := newPinRouteServer(t, pool)
	if _, err := pool.Exec(t.Context(), `DROP TABLE centry.social_pins`); err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"social", "elitea_core"} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			route := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedProject, conversation)
			pinRouteRequest(t, server, method, route, "00000000-0000-0000-0000-000000000007", http.StatusInternalServerError, nil)
		}
	}
}

func TestPublicPinRoutesConcurrentUpsertsKeepOneSharedRow(t *testing.T) {
	pool := newPinnedListingPool(t)
	conversation := seedPinnedListingConversation(t, pool, "concurrent pin", true)
	server := newPinRouteServer(t, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		family, actor := "social", "00000000-0000-0000-0000-000000000007"
		if i%2 == 1 {
			family, actor = "elitea_core", "00000000-0000-0000-0000-000000000008"
		}
		go func() {
			route := fmt.Sprintf("/api/v2/%s/pin/prompt_lib/%s/conversation/%s", family, pinnedProject, conversation)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+route, nil)
			if err != nil {
				results <- err
				return
			}
			request.Header.Set("X-Test-Actor", actor)
			response, err := server.Client().Do(request)
			if err == nil {
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
				if response.StatusCode != http.StatusOK {
					err = fmt.Errorf("concurrent pin returned HTTP %d", response.StatusCode)
				}
			}
			results <- err
		}()
	}
	for i := 0; i < cap(results); i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	var count int
	var lastPinner objectids.UserID
	if err := pool.QueryRow(t.Context(), `SELECT count(*), (array_agg(user_id))[1] FROM centry.social_pins
WHERE entity='conversation' AND project_id=$2 AND entity_id=$1`, conversation, pinnedProject).Scan(&count, &lastPinner); err != nil {
		t.Fatal(err)
	}
	if count != 1 || (lastPinner != objectids.UserIDFromTestNumber(7) && lastPinner != objectids.UserIDFromTestNumber(8)) {
		t.Fatalf("concurrent pin rows=%d last pinner=%s", count, lastPinner)
	}
	assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000007", conversation)
	assertHTTPPinned(t, server, "00000000-0000-0000-0000-000000000008", conversation)
}

// Concurrent first pins of one conversation must all succeed. The conversation
// row is read under a lock the pin later upgrades by stamping sync_at; a
// shared lock held by two pins that then both want to update the row is a
// deadlock, which surfaced as HTTP 500 under CI load. Repeating over fresh
// conversations makes the race window likely instead of rare.
func TestPublicPinRoutesConcurrentFirstPinsDoNotDeadlock(t *testing.T) {
	pool := newPinnedListingPool(t)
	server := newPinRouteServer(t, pool)
	for round := 0; round < 25; round++ {
		conversation := seedPinnedListingConversation(t, pool, fmt.Sprintf("deadlock round %d", round), true)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				route := fmt.Sprintf("/api/v2/social/pin/prompt_lib/%s/conversation/%s", pinnedProject, conversation)
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+route, nil)
				if err != nil {
					t.Error(err)
					return
				}
				request.Header.Set("X-Test-Actor", "00000000-0000-0000-0000-000000000007")
				response, err := server.Client().Do(request)
				if err != nil {
					t.Error(err)
					return
				}
				_ = response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Errorf("round %d: concurrent first pin returned HTTP %d", round, response.StatusCode)
				}
			}()
		}
		close(start)
		wg.Wait()
	}
}
