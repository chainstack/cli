package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
	"github.com/chainstack/cli/internal/chainstack"
)

// searchAPI is a fake API for one create whose answer is lost: the create is
// answered 500 and isn't listed yet. After it, each list answers from looks,
// in turn: "empty", "made" (the create has committed) or "503". onLook runs
// after each list after the create.
type searchAPI struct {
	mu       sync.Mutex
	posted   int
	looks    []string
	looked   int
	onLook   func(n int)
	answer   string // the create's answer: "" for a 500, "accepted" for a 201 with no resource, "hang500" for a 500 whose body never ends
	slowRead bool   // reading back the node or project found hangs until the request is cancelled
	existing bool   // the node and the project already have the name before the create
}

func (s *searchAPI) counts() (posted, looked int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posted, s.looked
}

func (s *searchAPI) look(w http.ResponseWriter, made []any) bool {
	if s.posted == 0 {
		if s.existing {
			b, _ := json.Marshal(map[string]any{"count": len(made), "next": nil, "results": made})
			_, _ = w.Write(b)
			return true
		}
		return false
	}
	state := s.looks[min(s.looked, len(s.looks)-1)]
	s.looked++
	if s.onLook != nil {
		defer s.onLook(s.looked)
	}
	switch state {
	case "503":
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Service unavailable."}}`))
	case "made":
		b, _ := json.Marshal(map[string]any{"count": len(made), "next": nil, "results": made})
		_, _ = w.Write(b)
	case "no-id": // a row with the name but no id: nothing to name
		_, _ = w.Write([]byte(`{"count":1,"next":null,"results":[{"name":"eth-ci","project":"PR-1"},{"name":"staging"}]}`))
	default:
		_, _ = w.Write([]byte(`{"count":0,"next":null,"results":[]}`))
	}
	return true
}

func newSearchAPI(t *testing.T, s *searchAPI) *fakeAPI {
	t.Helper()
	return newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.URL.Path == "/v2/projects/PR-1/":
			_, _ = w.Write([]byte(`{"id":"PR-1","name":"ci"}`))
		case r.URL.Path == "/v2/nodes/ND-1/" && s.slowRead: // the node found, read back
			s.mu.Unlock()
			<-r.Context().Done()
			s.mu.Lock()
		case r.URL.Path == "/v2/projects/PR-7/": // the project a held create made
			if s.slowRead {
				s.mu.Unlock()
				<-r.Context().Done()
				s.mu.Lock()
				return
			}
			_, _ = w.Write([]byte(`{"id":"PR-7","name":"staging"}`))
		case r.URL.Path == searchOptionsPath:
			_, _ = w.Write([]byte(`{"options":[{"blockchain":"BC-1","cloud":"CC-0016","region":"global1","provider":"chainstack_global","protocol":"ethereum","network":"ethereum-sepolia-testnet","features":[]}]}`))
		case r.Method == http.MethodPost:
			s.posted++
			switch s.answer {
			case "accepted":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{}`))
			case "hang500":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":`))
				w.(http.Flusher).Flush()
				s.mu.Unlock()
				<-r.Context().Done() // the body never ends
				s.mu.Lock()
			default:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Internal server error."}}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == nodesPath:
			made := map[string]any{
				"id": "ND-1", "name": "eth-ci", "project": "PR-1",
				"network": "ethereum-sepolia-testnet", "blockchain": "BC-1", "cloud": "CC-0016",
			}
			if !s.look(w, []any{made}) {
				_, _ = w.Write([]byte(`{"count":0,"next":null,"results":[]}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v2/projects/":
			if !s.look(w, []any{map[string]any{"id": "PR-7", "name": "staging"}}) {
				_, _ = w.Write([]byte(`{"count":0,"next":null,"results":[]}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

const searchOptionsPath = "/v2/deployment-options/"

var searchNodeCreate = []string{"nodes", "create", "--name", "eth-ci", "--project", "PR-1", "--network", "ethereum-sepolia-testnet"}

func searchHarness(t *testing.T, s *searchAPI) *harness {
	t.Helper()
	h := newHarness(t, newSearchAPI(t, s).URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	return h
}

// ctrlCDuringTheSearch cancels the run's context shortly after its first look,
// while the search sleeps before the next.
func ctrlCDuringTheSearch(t *testing.T, s *searchAPI, h *harness) {
	t.Helper()
	t.Cleanup(cli.SetCreateSettle(2*time.Minute, 10*time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.onLook = func(n int) {
		if n == 1 {
			go func() { time.Sleep(30 * time.Millisecond); cancel() }()
		}
	}
	h.ctx = ctx
}

// A search Ctrl-C cut short says nothing about whether the create was made: it
// is reported as interrupted, never as "probably wasn't made", which would
// invite a second create while the first may still commit.
func TestCreateSearch_CtrlCDuringTheSearchIsNotANoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		check string
	}{
		{"nodes", searchNodeCreate, "chainstack nodes list --project PR-1 --name eth-ci"},
		{"projects", []string{"projects", "create", "--name", "staging"}, "chainstack projects list --name staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &searchAPI{looks: []string{"empty"}}
			h := searchHarness(t, s)
			ctrlCDuringTheSearch(t, s, h)

			start := time.Now()
			res := h.run(tc.args...)

			assert.Less(t, time.Since(start), 5*time.Second, "Ctrl-C ended the search")
			assert.Equal(t, 130, res.code, res.err)
			errObj := errorOf(t, res.err)
			assert.Equal(t, "interrupted", errObj["code"])
			assert.Equal(t, "unknown", errObj["outcome"])
			assert.Contains(t, errObj["message"], "interrupted while looking for the")
			assert.NotContains(t, errObj["message"], "probably wasn't made")
			assert.Contains(t, errObj["hint"], "Wait a few minutes, then run `"+tc.check+"`")
		})
	}
}

// "Probably wasn't made" rests on the last look: an empty look followed by
// failed ones says nothing about a create that committed in between.
func TestCreateSearch_ALastLookThatFailedIsNotANoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"nodes", searchNodeCreate},
		{"projects", []string{"projects", "create", "--name", "staging"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(cli.SetCreateSettle(60*time.Millisecond, 5*time.Millisecond))
			s := &searchAPI{looks: []string{"empty", "503"}}

			res := searchHarness(t, s).run(tc.args...)

			assert.Equal(t, 2, res.code, res.err)
			errObj := errorOf(t, res.err)
			assert.Contains(t, errObj["message"], "failed too, so whether it was made isn't known")
			assert.NotContains(t, errObj["message"], "probably wasn't made")
			assert.Contains(t, errObj["hint"], "Wait a few minutes, then run")
			_, looked := s.counts()
			require.GreaterOrEqual(t, looked, 2, "it looked again after the empty look")
		})
	}
}

// projects create looks for its project the way nodes create looks for its
// node: a create the API held, that commits during the search, is found.
func TestCreateSearch_AProjectThatCommitsDuringTheSearchIsFound(t *testing.T) {
	t.Cleanup(cli.SetCreateSettle(time.Second, 5*time.Millisecond))
	s := &searchAPI{looks: []string{"empty", "empty", "made"}}

	res := searchHarness(t, s).run("projects", "create", "--name", "staging", "--reuse-existing")

	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "PR-7", decode(t, res.out)["id"])
	assert.Contains(t, res.err, "Looking for a project named")
	posted, _ := s.counts()
	assert.Equal(t, 1, posted, "one create, never sent again")
}

// A create the CLI couldn't look for — --allow-duplicate on a node — gets the
// hint to check later, not at once.
func TestCreateSearch_NoSearchMeansCheckLater(t *testing.T) {
	s := &searchAPI{looks: []string{"empty"}}

	res := searchHarness(t, s).run(append(searchNodeCreate, "--allow-duplicate")...)

	assert.Equal(t, 2, res.code, res.err)
	assert.Contains(t, errorOf(t, res.err)["hint"], "Wait a few minutes, then run `chainstack nodes list --project PR-1 --name eth-ci`")
}

// Ctrl-C during the search of a create the API accepted keeps the accepted
// answer: it was made, so don't run it again. Only the exit changes, to 130.
func TestCreateSearch_AnAcceptedCreateKeepsItsAnswerOnCtrlC(t *testing.T) {
	s := &searchAPI{looks: []string{"empty"}, answer: "accepted"}
	h := searchHarness(t, s)
	ctrlCDuringTheSearch(t, s, h)

	res := h.run("projects", "create", "--name", "staging")

	assert.Equal(t, 130, res.code, res.err)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "the API accepted the change, but its answer couldn't be read", errObj["message"])
	assert.Contains(t, errObj["hint"], "don't run this again")
}

// Ctrl-C while the create reads back the project it found, or while a 5xx
// answer's body is still arriving, exits 130 and never says to run it again.
func TestCreateSearch_CtrlCAroundTheSearchExits130(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		args     []string
	}{
		{"reading back the node found", "ND-1", append(searchNodeCreate, "--reuse-existing")},
		{"reading back the project found", "PR-7", []string{"projects", "create", "--name", "staging", "--reuse-existing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The create wasn't confirmed, so whether it made what was found stays unknown.
			t.Cleanup(cli.SetCreateSettle(time.Second, 5*time.Millisecond))
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			s := &searchAPI{looks: []string{"made"}, slowRead: true, onLook: func(int) {
				go func() { time.Sleep(50 * time.Millisecond); cancel() }()
			}}
			h := searchHarness(t, s)
			h.ctx = ctx

			res := h.run(tc.args...)

			assert.Equal(t, 130, res.code, res.err)
			errObj := errorOf(t, res.err)
			assert.Equal(t, tc.id, errObj["resource_id"])
			assert.Equal(t, "unknown", errObj["outcome"], "it follows a create the API didn't confirm")
			assert.Contains(t, errObj["hint"], "don't run create again")
		})
	}
	t.Run("reading back what was already there: nothing was sent", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		s := &searchAPI{looks: []string{"empty"}, slowRead: true, existing: true}
		h := searchHarness(t, s)
		h.ctx = ctx

		res := h.run("projects", "create", "--name", "staging", "--reuse-existing")

		assert.Equal(t, 130, res.code, res.err)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "PR-7", errObj["resource_id"])
		assert.NotContains(t, errObj, "outcome", "no create was sent")
		posted, _ := s.counts()
		assert.Zero(t, posted)
	})
	t.Run("a 5xx body still arriving", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		s := &searchAPI{looks: []string{"empty"}, answer: "hang500"}
		h := searchHarness(t, s)
		h.ctx = ctx

		res := h.run(searchNodeCreate...)

		assert.Equal(t, 130, res.code, res.err)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "interrupted", errObj["code"])
		assert.Contains(t, errObj["hint"], "Wait a few minutes, then run")
	})
}

// A row with the name but no id names nothing, so the search goes on.
func TestCreateSearch_ARowWithoutAnIDDoesNotEndTheSearch(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"nodes", searchNodeCreate},
		{"projects", []string{"projects", "create", "--name", "staging"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(cli.SetCreateSettle(60*time.Millisecond, 5*time.Millisecond))
			s := &searchAPI{looks: []string{"no-id"}}

			res := searchHarness(t, s).run(tc.args...)

			assert.Equal(t, 2, res.code, res.err)
			assert.Contains(t, errorOf(t, res.err)["message"], "probably wasn't made", "no row with an id ever appeared")
			_, looked := s.counts()
			assert.Greater(t, looked, 1, "it kept looking")
		})
	}
}

// Ctrl-C between the search's return and its result, with several resources
// found: as on the uninterrupted path, the hint is not to run create again,
// since another create would add one more.
func TestCreateSearch_InterruptedWithSeveralFoundSaysDontRunAgain(t *testing.T) {
	e := &chainstack.Error{
		Code: chainstack.CodeServerError, Message: "the request was sent, and the API answered HTTP 500",
		Outcome: chainstack.OutcomeUnknown, Exit: chainstack.ExitTransient,
	}

	got := cli.InterruptedSearch(e, errors.New("500"), "project", "chainstack projects list --name staging",
		[]string{"PR-7", "PR-8"})

	assert.Equal(t, chainstack.ExitInterrupted, got.Exit)
	assert.Contains(t, got.Message, "2 projects had appeared with the name: PR-7, PR-8")
	assert.Equal(t, "Run `chainstack projects list --name staging` to check them. Don't run create again.", got.Hint)
}
