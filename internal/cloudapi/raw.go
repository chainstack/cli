package cloudapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// RawList is a list read with every page fetched, each row kept as the API's
// JSON, for callers that pass the API's response through unchanged.
type RawList struct {
	Items   []json.RawMessage
	HasMore bool // the limit left rows out
	// Count is the API's count of rows on the last page, when the list was
	// read to its end; nil when the limit stopped it or the API sent none.
	// Rows can be added or removed between pages, so it may differ from
	// len(Items).
	Count *int
	// Duplicates is how many rows were dropped because a row with the same
	// id came first — a row the list's changes moved onto a later page, or
	// pages the API repeated.
	Duplicates int
}

// maxListPages bounds paging: at the API's page size of 100, 100,000 rows.
const maxListPages = 1000

// ListProjectsRaw returns every project from v2, or the first limit when
// limit is above 0.
func (c *Client) ListProjectsRaw(ctx context.Context, f ProjectFilter, limit int) (RawList, error) {
	return c.listRaw(ctx, c.resourceURL("v2", "/projects/", f.values()), limit)
}

// GetProjectRaw returns a project from v2.
func (c *Client) GetProjectRaw(ctx context.Context, id string) (json.RawMessage, error) {
	return c.getRaw(ctx, c.resourceURL("v2", "/projects/"+url.PathEscape(id)+"/", nil))
}

// DeploymentOptionsRaw returns v2's deployment options. The API sends them in
// one response and reads no query parameters.
func (c *Client) DeploymentOptionsRaw(ctx context.Context) ([]json.RawMessage, error) {
	var resp struct {
		Options []json.RawMessage `json:"options"`
	}
	if err := c.getInto(ctx, c.resourceURL("v2", "/deployment-options/", nil), &resp); err != nil {
		return nil, err
	}
	if resp.Options == nil {
		return []json.RawMessage{}, nil
	}
	return resp.Options, nil
}

// ProjectChanges is a project's create or update body: only the fields set
// are sent, so an empty description clears it.
type ProjectChanges struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

// CreateProjectRaw creates a project on v2 and returns it.
func (c *Client) CreateProjectRaw(ctx context.Context, body ProjectChanges) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.send(ctx, http.MethodPost, c.resourceURL("v2", "/projects/", nil), body, &raw, true, createTimeout)
	return raw, err
}

// UpdateProjectRaw changes a project on v2 and returns it.
func (c *Client) UpdateProjectRaw(ctx context.Context, id string, body ProjectChanges) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.sendInto(ctx, http.MethodPatch, c.resourceURL("v2", "/projects/"+url.PathEscape(id)+"/", nil), body, &raw)
	return raw, err
}

// DeleteProject deletes a project on v2. The API refuses a project with nodes
// in it: 403, code protected.
func (c *Client) DeleteProject(ctx context.Context, id string) error {
	return c.sendInto(ctx, http.MethodDelete, c.resourceURL("v2", "/projects/"+url.PathEscape(id)+"/", nil), nil, nil)
}

// ListAccessRulesRaw returns every access rule on a node, or the first limit
// when limit is above 0.
func (c *Client) ListAccessRulesRaw(ctx context.Context, nodeID string, f AccessRuleFilter, limit int) (RawList, error) {
	return c.listRaw(ctx, c.resourceURL("v2", accessRulesPath(nodeID), f.values()), limit)
}

// GetAccessRuleRaw returns one access rule on a node.
func (c *Client) GetAccessRuleRaw(ctx context.Context, nodeID, ruleID string) (json.RawMessage, error) {
	return c.getRaw(ctx, c.resourceURL("v2", accessRulesPath(nodeID)+url.PathEscape(ruleID)+"/", nil))
}

// CreateAccessRuleRaw creates an access rule on a node and returns it.
func (c *Client) CreateAccessRuleRaw(ctx context.Context, nodeID string, body AccessRuleCreate) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.sendInto(ctx, http.MethodPost, c.resourceURL("v2", accessRulesPath(nodeID), nil), body, &raw)
	return raw, err
}

// UpdateAccessRuleRaw changes an access rule's value or status and returns it.
func (c *Client) UpdateAccessRuleRaw(ctx context.Context, nodeID, ruleID string, body AccessRuleUpdate) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.sendInto(ctx, http.MethodPatch, c.resourceURL("v2", accessRulesPath(nodeID)+url.PathEscape(ruleID)+"/", nil), body, &raw)
	return raw, err
}

// ListNodesRaw returns every node from v2.
func (c *Client) ListNodesRaw(ctx context.Context) (RawList, error) {
	return c.listRaw(ctx, c.resourceURL("v2", "/nodes/", nil), 0)
}

// ListNodesMatching returns the v2 nodes keep accepts, in the API's order,
// and stops paging at the first match past limit: Items holds at most limit
// rows, and HasMore says whether one more matched. A large organization's
// list is then read only as far as the matches need.
func (c *Client) ListNodesMatching(ctx context.Context, keep func(json.RawMessage) bool, limit int) (RawList, error) {
	return c.listRawKeep(ctx, c.resourceURL("v2", "/nodes/", nil), limit, keep)
}

// ListNodesV1Raw returns every node from v1, which has fields v2 doesn't
// return yet.
func (c *Client) ListNodesV1Raw(ctx context.Context) (RawList, error) {
	return c.listRaw(ctx, c.resourceURL("v1", "/nodes/", nil), 0)
}

// GetNodeRaw returns a node from v2.
func (c *Client) GetNodeRaw(ctx context.Context, id string) (json.RawMessage, error) {
	return c.getRaw(ctx, c.resourceURL("v2", "/nodes/"+url.PathEscape(id)+"/", nil))
}

// GetNodeV1Raw returns a node from v1, which has fields v2 doesn't return yet.
func (c *Client) GetNodeV1Raw(ctx context.Context, id string) (json.RawMessage, error) {
	return c.getRaw(ctx, c.resourceURL("v1", "/nodes/"+url.PathEscape(id)+"/", nil))
}

// NodeCreate is v2's node create body: ids from projects list and
// deployment-options list.
type NodeCreate struct {
	Name       string `json:"name"`
	Project    string `json:"project"`
	Blockchain string `json:"blockchain"`
	Cloud      string `json:"cloud"`
}

// CreateNodeRaw creates a node on v2 and returns v2's node.
func (c *Client) CreateNodeRaw(ctx context.Context, body NodeCreate) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.send(ctx, http.MethodPost, c.resourceURL("v2", "/nodes/", nil), body, &raw, true, createTimeout)
	return raw, err
}

// RenameNodeRaw renames a node on v2 and returns v2's node.
func (c *Client) RenameNodeRaw(ctx context.Context, id, name string) (json.RawMessage, error) {
	body := struct {
		Name string `json:"name"`
	}{Name: name}
	var raw json.RawMessage
	err := c.sendInto(ctx, http.MethodPatch, c.resourceURL("v2", "/nodes/"+url.PathEscape(id)+"/", nil), body, &raw)
	return raw, err
}

// DeleteNode deletes a node on v2.
func (c *Client) DeleteNode(ctx context.Context, id string) error {
	return c.sendInto(ctx, http.MethodDelete, c.resourceURL("v2", "/nodes/"+url.PathEscape(id)+"/", nil), nil, nil)
}

func (c *Client) getRaw(ctx context.Context, rawURL string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.getInto(ctx, rawURL, &raw)
	return raw, err
}

// listPage is one page of a paginated list response.
type listPage struct {
	Count   *int              `json:"count"`
	Next    *string           `json:"next"`
	Results []json.RawMessage `json:"results"`
}

// listConcurrency bounds the pages a list fetches at once, well inside the
// API's rate limits.
const listConcurrency = 8

// listRaw fetches a list's pages until the last one, or until limit rows when
// limit is above 0, and says whether the limit left rows out. A row whose id
// came before is dropped, so no id appears twice. An API error on any page
// fails the whole list, and paging that can't reach the last page returns an
// IncompleteListError. With the limit met, the rest of the list isn't
// fetched, so an unusable link after it doesn't matter.
//
// Page 1 shows how the list pages — its count, its row count, and its `next`
// link's page number or offset — so the pages after it are read ahead,
// listConcurrency at a time, and added in order. A page read ahead is used only
// if the page before it links to it, and reading stops once the list is done,
// so a wrong count costs at most one window of requests and an error on a page
// past the end is never looked at. If the pages don't line up — a page that
// links elsewhere, a page the links lead to that answers 404 or comes back
// without its rows, a 429, or a last page that still links on — the read
// follows `next` one page at a time from the last page it has, as it does when
// page 1 gives no plan. Pages read ahead skip the client's retry on a 429: the
// walk fetches the page again, with it. A page the links still lead to that no
// longer exists means the list changed while it was read: an
// IncompleteListError, so the caller can run it again.
func (c *Client) listRaw(ctx context.Context, listURL string, limit int) (RawList, error) {
	return c.listRawKeep(ctx, listURL, limit, nil)
}

// listRawKeep is listRaw with keep, when not nil, choosing the rows: only rows
// it accepts are kept and count toward limit, and with a limit the read stops
// at the first kept row past it, so HasMore is exact. Count stays nil: the
// API's count is of every row, not the ones kept.
func (c *Client) listRawKeep(ctx context.Context, listURL string, limit int, keep func(json.RawMessage) bool) (RawList, error) {
	w := &listWalk{
		c: c, listURL: listURL, limit: limit, keep: keep,
		list: RawList{Items: []json.RawMessage{}}, fetched: map[string]bool{}, ids: map[string]bool{},
	}
	if progress, ok := ctx.Value(listProgressKey{}).(func(ListProgress)); ok {
		w.progress = progress
	}
	return w.run(ctx)
}

// ListProgress is how far a list read has got: the rows so far, and the rows
// it expects to read — the API's count, capped at the limit — or 0 when the
// API sent no count.
type ListProgress struct {
	Rows  int
	Total int
}

type listProgressKey struct{}

// WithListProgress returns a context under which a list read calls fn after
// each page it adds while more pages follow, from the goroutine that started
// the read. Only the list read with that context reports.
func WithListProgress(ctx context.Context, fn func(ListProgress)) context.Context {
	return context.WithValue(ctx, listProgressKey{}, fn)
}

// listWalk is one list read: the rows so far and the pages fetched.
type listWalk struct {
	c        *Client
	listURL  string
	limit    int
	list     RawList
	fetched  map[string]bool
	ids      map[string]bool
	progress func(ListProgress)
	total    int // the rows the read expects, for progress; 0 when unknown
	keep     func(json.RawMessage) bool
	scanned  int // rows read, kept or not
}

func (w *listWalk) run(ctx context.Context) (RawList, error) {
	first, err := w.fetch(ctx, w.listURL, "")
	if err != nil {
		return RawList{}, err
	}
	if first.Count != nil && *first.Count > 0 {
		w.total = *first.Count
		if w.limit > 0 && w.keep == nil {
			w.total = min(w.total, w.limit)
		}
	}
	if w.add(first) {
		return w.list, nil
	}
	last := first
	tail := w.plan(first)
	ahead := w.readAhead(ctx, tail)
	defer ahead.stop()
	for i, pageURL := range tail {
		if !w.linksTo(last, pageURL) { // the list changed: this isn't the next page, so don't wait for it
			break
		}
		r := ahead.result(i)
		if r.err != nil {
			if walkRecovers(r.err) {
				break
			}
			return RawList{}, r.err
		}
		w.fetched[pageURL] = true
		if w.add(r.page) {
			return w.list, nil
		}
		last = r.page
		ahead.accepted(i)
	}
	ahead.stop() // before the walk, so pages read ahead don't run alongside it
	return w.walk(ctx, last)
}

// linksTo reports whether page's `next` link leads to pageURL — that a page
// read ahead really is the page after it.
func (w *listWalk) linksTo(page listPage, pageURL string) bool {
	if page.Next == nil {
		return false
	}
	following, ok := w.c.nextPageURL(w.listURL, *page.Next)
	return ok && following == pageURL
}

// add appends a page's rows, dropping ids that came before, and reports
// whether the list is done: the limit met, or no page after this one.
func (w *listWalk) add(page listPage) bool {
	if w.keep != nil {
		return w.addKept(page)
	}
	for _, row := range page.Results {
		if id := rowID(row); id != "" {
			if w.ids[id] {
				w.list.Duplicates++
				continue
			}
			w.ids[id] = true
		}
		w.list.Items = append(w.list.Items, row)
	}
	more := page.Next != nil && *page.Next != ""
	if w.limit > 0 && len(w.list.Items) >= w.limit {
		switch {
		case len(w.list.Items) > w.limit: // rows already fetched are left out
			w.list.HasMore = true
		case !more: // the last page, read to its end
			w.list.Count = page.Count
		case page.Count != nil: // exact, where a `next` link may lead to an empty page
			w.list.HasMore = *page.Count > w.limit
		default:
			w.list.HasMore = true
		}
		w.list.Items = w.list.Items[:w.limit]
		return true
	}
	if !more {
		w.list.Count = page.Count
		return true
	}
	if w.progress != nil {
		w.progress(ListProgress{Rows: len(w.list.Items), Total: max(w.total, 0)})
	}
	return false
}

// addKept is add with keep: it appends the rows keep accepts and reports
// whether the list is done — a kept row past the limit found, or no page
// after this one.
func (w *listWalk) addKept(page listPage) bool {
	for _, row := range page.Results {
		if id := rowID(row); id != "" {
			if w.ids[id] {
				w.list.Duplicates++
				continue
			}
			w.ids[id] = true
		}
		w.scanned++
		if !w.keep(row) {
			continue
		}
		w.list.Items = append(w.list.Items, row)
		if w.limit > 0 && len(w.list.Items) > w.limit {
			w.list.Items = w.list.Items[:w.limit]
			w.list.HasMore = true
			return true
		}
	}
	if page.Next == nil || *page.Next == "" {
		return true
	}
	if w.progress != nil {
		w.progress(ListProgress{Rows: w.scanned, Total: max(w.total, 0)})
	}
	return false
}

// walk follows `next` from page, one page at a time, to the end of the list.
// page has a `next` link: add returned false for it.
func (w *listWalk) walk(ctx context.Context, page listPage) (RawList, error) {
	for {
		link := *page.Next
		following, ok := w.c.nextPageURL(w.listURL, link)
		switch {
		case !ok:
			return RawList{}, &IncompleteListError{Reason: "the API's link to the next page is unusable", Next: link}
		case w.fetched[following]:
			return RawList{}, &IncompleteListError{Reason: "the API's link to the next page leads back to a page already fetched", Next: link}
		case len(w.fetched) >= maxListPages:
			return RawList{}, &IncompleteListError{Reason: "the list runs past 1,000 pages", Next: link}
		}
		next, err := w.fetch(ctx, following, link)
		if apiErr := (*APIError)(nil); errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			// One 404 can't tell a list that shrank from one whose parent was
			// deleted mid-read; running it again can — a deleted node then
			// answers 404 on page 1. So it's incomplete_list, with the API's own
			// message kept as evidence.
			reason := "the list changed while it was read: the page the API's link leads to answered 404"
			if msg := strings.TrimSpace(apiErr.Message); msg != "" {
				reason += ": " + msg
			}
			return RawList{}, &IncompleteListError{Reason: reason, Next: link}
		}
		if err != nil {
			return RawList{}, err
		}
		if w.add(next) {
			return w.list, nil
		}
		page = next
	}
}

// fetch gets one page, records it as fetched, and names link — the API's
// `next` link that led to it — in an IncompleteListError, as evidence.
func (w *listWalk) fetch(ctx context.Context, pageURL, link string) (listPage, error) {
	w.fetched[pageURL] = true
	page, err := w.c.getPage(ctx, pageURL, true)
	if incomplete := (*IncompleteListError)(nil); errors.As(err, &incomplete) {
		incomplete.Next = link
	}
	return page, err
}

// plan returns the URLs of the pages after first, in order, from what first
// says: its count and row count, and its `next` link — page=2, or an offset
// equal to page 1's row count. With a limit, only the pages it needs. nil when
// first gives no consistent plan — no count, no rows, another paging style —
// and the read walks `next`.
func (w *listWalk) plan(first listPage) []string {
	if first.Count == nil || *first.Count <= 0 || len(first.Results) == 0 {
		return nil
	}
	link, err := url.Parse(*first.Next)
	if err != nil {
		return nil
	}
	q := link.Query()
	key, step := "page", 1
	size := len(first.Results)
	switch {
	case q.Get("page") == "2":
	case q.Get("offset") == strconv.Itoa(size): // the next offset is page 1's row count
		key, step = "offset", size
	default:
		return nil
	}
	pages := *first.Count / size // rounded up below, without the overflow (count + size - 1) can hit
	if *first.Count%size != 0 {
		pages++
	}
	if w.limit > 0 && w.keep == nil {
		pages = min(pages, (w.limit+size-1)/size)
	}
	pages = min(pages, maxListPages)
	urls := make([]string, 0, max(pages-1, 0))
	for n := 2; n <= pages; n++ {
		value := n
		if key == "offset" {
			value = (n - 1) * step
		}
		u, ok := w.c.nextPageURL(w.listURL, *first.Next)
		if !ok {
			return nil
		}
		parsed, err := url.Parse(u)
		if err != nil {
			return nil
		}
		pq := parsed.Query()
		pq.Set(key, strconv.Itoa(value))
		parsed.RawQuery = pq.Encode()
		urls = append(urls, parsed.String())
	}
	return urls
}

// pageResult is one page read ahead.
type pageResult struct {
	page listPage
	err  error
}

// readAhead fetches the pages in urls in the background, without the client's
// retry: the first listConcurrency at once, then one more each time run accepts
// a page and the list goes on, so at most listConcurrency are in flight and none
// is more than listConcurrency pages past the last page accepted.
type readAhead struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	w       *listWalk
	urls    []string
	results []chan pageResult
	running sync.WaitGroup
}

func (w *listWalk) readAhead(ctx context.Context, urls []string) *readAhead {
	ctx, cancel := context.WithCancelCause(ctx)
	ra := &readAhead{ctx: ctx, cancel: cancel, w: w, urls: urls, results: make([]chan pageResult, len(urls))}
	for i := range urls {
		ra.results[i] = make(chan pageResult, 1)
	}
	for i := range min(listConcurrency, len(urls)) {
		ra.launch(i)
	}
	return ra
}

func (ra *readAhead) launch(i int) {
	ra.running.Add(1)
	go func() {
		defer ra.running.Done()
		page, err := ra.w.c.getPage(ra.ctx, ra.urls[i], false)
		ra.results[i] <- pageResult{page: page, err: err}
	}()
}

// result waits for page i.
func (ra *readAhead) result(i int) pageResult {
	return <-ra.results[i]
}

// accepted starts the page listConcurrency after page i, once run has taken
// page i and the list goes on — never sooner, so a list that ends early
// costs no request past the first window.
func (ra *readAhead) accepted(i int) {
	if j := i + listConcurrency; j < len(ra.urls) {
		ra.launch(j)
	}
}

// ErrNotNeeded is the cause to cancel a request's context with when its result
// is no longer needed: pages read ahead after the list is done, or one of two
// reads when the other failed. A request it cancels isn't logged — it didn't
// fail.
var ErrNotNeeded = errors.New("cloud: the request is no longer needed")

// stop cancels the pages still in flight and waits for them, so every request
// that got a response is logged before the list call returns; their results go
// unread. Calling it again does nothing more.
func (ra *readAhead) stop() {
	ra.cancel(ErrNotNeeded)
	ra.running.Wait()
}

// walkRecovers reports an error on a page read ahead that the walk takes over
// from rather than failing the read: a 404 or a page without its rows (the list
// may have changed while it was read), or a 429, which pages read side by side
// are likelier to hit and the walk fetches again with the client's retry.
func walkRecovers(err error) bool {
	var apiErr *APIError
	var incomplete *IncompleteListError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusTooManyRequests
	}
	return errors.As(err, &incomplete)
}

// rowID is a row's string id, or "" when it has none.
func rowID(row json.RawMessage) string {
	var r struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(row, &r) != nil {
		return ""
	}
	return r.ID
}

// getPage fetches one list page, with the client's retry on a 429 when retry
// is true. A page without a results array — an empty body included — means the
// list can't be read completely; listRaw adds the link that led to the page.
func (c *Client) getPage(ctx context.Context, pageURL string, retry bool) (listPage, error) {
	var raw json.RawMessage
	if err := c.send(ctx, http.MethodGet, pageURL, nil, &raw, retry, requestTimeout); err != nil {
		return listPage{}, err
	}
	var page listPage
	if err := json.Unmarshal(raw, &page); err != nil || page.Results == nil {
		return listPage{}, &IncompleteListError{Reason: "the API sent a page without its rows"}
	}
	return page, nil
}
