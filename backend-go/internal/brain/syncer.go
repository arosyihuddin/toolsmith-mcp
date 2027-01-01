package brain

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	localSyncDebounce  = 300 * time.Millisecond
	legacySyncInterval = 30 * time.Second
	maxSyncBackoff     = 60 * time.Second
)

// StartBackgroundSync starts the replica scheduler. It is safe to call once per
// application handler; the returned function stops timers and all watch streams.
func (m *Manager) StartBackgroundSync(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	s := &syncScheduler{manager: m, ctx: ctx, timers: map[string]*time.Timer{}, backoff: map[string]time.Duration{}, watches: map[string]context.CancelFunc{}}
	changes, unsubscribe := m.bus.SubscribeBrain()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			unsubscribe()
			cancel()
			s.mu.Lock()
			for _, timer := range s.timers {
				timer.Stop()
			}
			for _, stopWatch := range s.watches {
				stopWatch()
			}
			s.mu.Unlock()
		})
	}
	for _, link := range m.replicaLinks() {
		if link.State == "ready" || link.State == "offline" || link.State == "pending" || link.State == "disconnecting" {
			s.schedule(link.Project, 0)
		}
		s.ensureWatch(link)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case change := <-changes:
				if change.Source != "local" {
					continue
				}
				link, err := m.link(change.Project)
				if err != nil || link.Mode != "replica" || link.Brain != change.Brain {
					continue
				}
				s.ensureWatch(link)
				s.schedule(link.Project, localSyncDebounce)
			}
		}
	}()
	return stop
}

type syncScheduler struct {
	manager *Manager
	ctx     context.Context
	mu      sync.Mutex
	timers  map[string]*time.Timer
	backoff map[string]time.Duration
	watches map[string]context.CancelFunc
}

func (m *Manager) replicaLinks() []Link {
	rows, err := m.db.Query(`SELECT project,brain,replica,mode,categories,COALESCE(endpoint,''),COALESCE(credential,''),cursor,checkpoint,pull_only,state,synced FROM brain_links WHERE mode='replica'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var links []Link
	for rows.Next() {
		var l Link
		var categoriesJSON string
		if rows.Scan(&l.Project, &l.Brain, &l.Replica, &l.Mode, &categoriesJSON, &l.Endpoint, &l.Credential, &l.Cursor, &l.Checkpoint, &l.PullOnly, &l.State, &l.Synced) == nil {
			_ = json.Unmarshal([]byte(categoriesJSON), &l.Categories)
			links = append(links, l)
		}
	}
	return links
}

func (s *syncScheduler) schedule(project string, delay time.Duration) {
	if s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scheduleLocked(project, delay)
}
func (s *syncScheduler) scheduleLocked(project string, delay time.Duration) {
	if old := s.timers[project]; old != nil {
		old.Stop()
	}
	s.timers[project] = time.AfterFunc(delay, func() {
		s.mu.Lock()
		delete(s.timers, project)
		s.mu.Unlock()
		link, err := s.manager.link(project)
		if err != nil {
			return
		}
		before := link.State
		_, _ = s.manager.Sync(s.ctx, link)
		if current, e := s.manager.link(project); e == nil && current.State != before {
			s.manager.publish(project, current.Brain, current.Replica, "remote")
		}
		s.afterSync(project)
	})
}
func (s *syncScheduler) afterSync(project string) {
	l, e := s.manager.link(project)
	if e != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch l.State {
	case "pending":
		s.backoff[project] = 0
		s.scheduleLocked(project, 0)
	case "offline", "disconnecting":
		d := s.backoff[project]
		if d == 0 {
			d = 500 * time.Millisecond
		}
		d *= 2
		if d > maxSyncBackoff {
			d = maxSyncBackoff
		}
		s.backoff[project] = d
		s.scheduleLocked(project, d)
	default:
		delete(s.backoff, project)
	}
}

func (s *syncScheduler) ensureWatch(link Link) {
	if link.Mode != "replica" || link.Endpoint == "" || link.Credential == "" || (link.State != "ready" && link.State != "pending" && link.State != "offline") {
		return
	}
	s.mu.Lock()
	if _, ok := s.watches[link.Project]; ok {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.watches[link.Project] = cancel
	s.mu.Unlock()
	go s.watchLoop(ctx, link)
}
func (s *syncScheduler) watchLoop(ctx context.Context, link Link) {
	defer func() { s.mu.Lock(); delete(s.watches, link.Project); s.mu.Unlock() }()
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		current, linkErr := s.manager.link(link.Project)
		if linkErr != nil || current.Replica != link.Replica || (current.State != "ready" && current.State != "pending" && current.State != "offline") {
			return
		}
		started := time.Now()
		result, status := s.openWatch(ctx, link)
		if ctx.Err() != nil {
			return
		}
		if status == http.StatusForbidden {
			// Older hubs reject the unknown watch action with 403; exchange
			// distinguishes that case from an actually revoked peer.
			current, e := s.manager.link(link.Project)
			before := ""
			if e == nil {
				before = current.State
				_, _ = s.manager.Sync(ctx, current)
			}
			current, e = s.manager.link(link.Project)
			if e == nil && current.State != before {
				s.manager.publish(link.Project, current.Brain, current.Replica, "remote")
			}
			if e != nil || current.State == "revoked" {
				return
			}
			status = http.StatusNotFound
		}
		if status == http.StatusUpgradeRequired {
			_, _ = s.manager.db.Exec("UPDATE brain_links SET state='incompatible' WHERE project=? AND replica=?", link.Project, link.Replica)
			return
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusBadRequest {
			s.schedule(link.Project, legacySyncInterval)
			if !sleepContext(ctx, legacySyncInterval) {
				return
			}
			continue
		}
		if result {
			s.schedule(link.Project, 0)
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		} else {
			backoff *= 2
			if backoff > maxSyncBackoff {
				backoff = maxSyncBackoff
			}
		}
		if !sleepContext(ctx, backoff) {
			return
		}
	}
}

func (s *syncScheduler) openWatch(ctx context.Context, link Link) (bool, int) {
	if !validEndpoint(link.Endpoint) {
		return false, 0
	}
	body := mustJSON(map[string]any{"protocol": 1, "brain": link.Brain, "replica": link.Replica})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(link.Endpoint, "/")+"/brain/v1/watch", strings.NewReader(string(body)))
	if err != nil {
		return false, 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+link.Credential)
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return false, 0
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return false, res.StatusCode
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return false, http.StatusBadGateway
	}
	reader := bufio.NewReader(res.Body)
	changed := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return changed, 0
			}
			return changed, 0
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var v struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &v) == nil {
			current, e := s.manager.link(link.Project)
			if e == nil && current.Replica == link.Replica && v.Seq > current.Cursor {
				changed = true
				s.schedule(link.Project, 0)
			}
		}
	}
}

// normalizePendingParentArrays keeps the wire representation compatible with
// the Bun schema: parents is always an array, including for root revisions.
func (m *Manager) normalizePendingParentArrays(ctx context.Context, link Link) error {
	rows, err := m.db.QueryContext(ctx, "SELECT revision,payload FROM brain_events WHERE project=? AND brain=? AND pending=1", link.Project, link.Brain)
	if err != nil {
		return err
	}
	type pendingPayload struct {
		revision string
		event    Change
	}
	updates := make([]pendingPayload, 0)
	for rows.Next() {
		var revision, raw string
		var event Change
		if err = rows.Scan(&revision, &raw); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(raw), &event); err != nil {
			rows.Close()
			return err
		}
		if event.Parents == nil {
			event.Parents = []string{}
			updates = append(updates, pendingPayload{revision: revision, event: event})
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, update := range updates {
		if _, err = m.db.ExecContext(ctx, "UPDATE brain_events SET payload=? WHERE project=? AND brain=? AND revision=?", string(mustJSON(update.event)), link.Project, link.Brain, update.revision); err != nil {
			return err
		}
	}
	return nil
}

// rebasePendingChanges finds missing parent revisions in the hub journal and
// reissues only the local ancestor closure needed by pending changes. Original
// local rows are retained; superseded pending rows are made non-pending.
func (m *Manager) rebasePendingChanges(ctx context.Context, link Link) (bool, error) {
	remoteByItem := map[string]map[string]bool{}
	cursor := int64(0)
	var checkpoint any
	for {
		body := map[string]any{"brain": link.Brain, "replica": link.Replica, "cursor": cursor, "checkpoint": checkpoint, "changes": []Change{}}
		raw, err := remote(link.Endpoint, "exchange", link.Credential, body)
		if err != nil {
			return false, err
		}
		var result page
		if err = json.Unmarshal(raw, &result); err != nil || result.Brain != link.Brain {
			return false, errors.New("invalid hub journal while rebasing pending changes")
		}
		if result.More && len(result.Entries) == 0 {
			return false, errors.New("empty hub journal page while rebasing pending changes")
		}
		for _, entry := range result.Entries {
			if entry.Seq <= cursor || !allowed(link, entry.Event.Kind) || unsafe(entry.Event.Author+string(entry.Event.Value)) {
				return false, errors.New("invalid hub event while rebasing pending changes")
			}
			item := entry.Event.Kind + ":" + entry.Event.ID
			if remoteByItem[item] == nil {
				remoteByItem[item] = map[string]bool{}
			}
			remoteByItem[item][entry.Event.Revision] = true
			cursor, checkpoint = entry.Seq, entry.Event.Revision
		}
		if !result.More {
			break
		}
	}

	rows, err := m.db.QueryContext(ctx, "SELECT payload,pending FROM brain_events WHERE project=? AND brain=? ORDER BY seq", link.Project, link.Brain)
	if err != nil {
		return false, err
	}
	localByRevision := map[string]Change{}
	pending := make([]Change, 0)
	pendingByRevision := map[string]bool{}
	for rows.Next() {
		var raw string
		var isPending int
		var event Change
		if err = rows.Scan(&raw, &isPending); err != nil {
			rows.Close()
			return false, err
		}
		if err = json.Unmarshal([]byte(raw), &event); err != nil {
			rows.Close()
			return false, err
		}
		localByRevision[event.Revision] = event
		if isPending == 1 {
			pending = append(pending, event)
			pendingByRevision[event.Revision] = true
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	replacements := map[string]string{}
	visiting := map[string]bool{}
	changed := false
	var ensure func(string, string) (string, error)
	ensure = func(revision, item string) (string, error) {
		if remoteByItem[item][revision] {
			return revision, nil
		}
		if replacement, ok := replacements[revision]; ok {
			return replacement, nil
		}
		event, ok := localByRevision[revision]
		if !ok || event.Kind+":"+event.ID != item {
			return "", fmt.Errorf("missing local parent revision %s for %s", revision, item)
		}
		if visiting[revision] {
			return "", errors.New("cyclic Brain revision ancestry")
		}
		visiting[revision] = true
		parents := append([]string{}, event.Parents...)
		parentsChanged := event.Parents == nil
		for i, parent := range parents {
			mapped, mapErr := ensure(parent, item)
			if mapErr != nil {
				return "", mapErr
			}
			if mapped != parent {
				parents[i], parentsChanged = mapped, true
			}
		}
		delete(visiting, revision)
		if pendingByRevision[revision] && event.Origin == link.Replica && !parentsChanged {
			return revision, nil
		}
		if pendingByRevision[revision] && event.Origin == link.Replica && event.Parents == nil && len(parents) == 0 {
			event.Parents = []string{}
			if _, err := m.db.ExecContext(ctx, "UPDATE brain_events SET payload=? WHERE project=? AND brain=? AND revision=?", string(mustJSON(event)), link.Project, link.Brain, revision); err != nil {
				return "", err
			}
			localByRevision[revision] = event
			changed = true
			return revision, nil
		}
		originalRevision := event.Revision
		event.Revision = uuid.NewString()
		event.Origin = link.Replica
		event.Parents = parents
		if err := m.append(link.Project, link.Brain, event, true, true); err != nil {
			return "", err
		}
		if pendingByRevision[originalRevision] {
			if _, err := m.db.ExecContext(ctx, "UPDATE brain_events SET pending=0 WHERE project=? AND brain=? AND revision=?", link.Project, link.Brain, originalRevision); err != nil {
				return "", err
			}
			pendingByRevision[originalRevision] = false
		}
		replacements[revision] = event.Revision
		localByRevision[event.Revision] = event
		pendingByRevision[event.Revision] = true
		changed = true
		return event.Revision, nil
	}

	for _, event := range pending {
		originalRevision := event.Revision
		if event.Parents == nil {
			event.Parents = []string{}
			if _, err = m.db.ExecContext(ctx, "UPDATE brain_events SET payload=? WHERE project=? AND brain=? AND revision=?", string(mustJSON(event)), link.Project, link.Brain, originalRevision); err != nil {
				return false, err
			}
			localByRevision[originalRevision] = event
			changed = true
		}
		item := event.Kind + ":" + event.ID
		parents := append([]string{}, event.Parents...)
		parentsChanged := false
		for i, parent := range parents {
			mapped, mapErr := ensure(parent, item)
			if mapErr != nil {
				return false, mapErr
			}
			if mapped != parent {
				parents[i], parentsChanged = mapped, true
			}
		}
		if !parentsChanged {
			continue
		}
		event.Revision = uuid.NewString()
		event.Origin = link.Replica
		event.Parents = parents
		if err = m.append(link.Project, link.Brain, event, true, true); err != nil {
			return false, err
		}
		if _, err = m.db.ExecContext(ctx, "UPDATE brain_events SET pending=0 WHERE project=? AND brain=? AND revision=?", link.Project, link.Brain, originalRevision); err != nil {
			return false, err
		}
		changed = true
	}
	if !changed {
		return false, nil
	}
	_, err = m.db.ExecContext(ctx, "UPDATE brain_links SET state='pending' WHERE project=? AND replica=?", link.Project, link.Replica)
	return true, err
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// recover fetches a complete remote journal before replacing the cursor, then
// replays local revisions in causal order while preserving the local journal.
func (m *Manager) recover(ctx context.Context, link Link) (any, error) {
	unlock := m.lockProjectSync(link.Project)
	defer unlock()
	if link.Mode != "replica" {
		return nil, errors.New("replica required")
	}
	remoteEvents := make([]Change, 0)
	remoteByRevision := map[string]Change{}
	cursor := int64(0)
	var checkpoint any
	for {
		body := map[string]any{"brain": link.Brain, "replica": link.Replica, "cursor": cursor, "checkpoint": checkpoint, "changes": []Change{}}
		raw, err := remote(link.Endpoint, "exchange", link.Credential, body)
		if err != nil {
			return nil, err
		}
		var result page
		if err = json.Unmarshal(raw, &result); err != nil || result.Brain != link.Brain {
			return nil, errors.New("invalid recovery page")
		}
		if result.More && len(result.Entries) == 0 {
			return nil, errors.New("empty recovery page")
		}
		for _, entry := range result.Entries {
			if entry.Seq <= cursor || !allowed(link, entry.Event.Kind) || unsafe(entry.Event.Author+string(entry.Event.Value)) {
				return nil, errors.New("invalid recovery event")
			}
			remoteEvents = append(remoteEvents, entry.Event)
			remoteByRevision[entry.Event.Revision] = entry.Event
			cursor, checkpoint = entry.Seq, entry.Event.Revision
		}
		if !result.More {
			break
		}
	}
	conflicts, err := m.conflicts(link)
	if err != nil || len(conflicts) > 0 {
		return nil, errors.New("resolve local conflicts before recovery")
	}
	rows, err := m.db.QueryContext(ctx, "SELECT payload FROM brain_events WHERE project=? AND brain=? ORDER BY seq", link.Project, link.Brain)
	if err != nil {
		return nil, err
	}
	local := make([]Change, 0)
	for rows.Next() {
		var raw string
		var ev Change
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &ev); err != nil {
			rows.Close()
			return nil, err
		}
		local = append(local, ev)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Append the complete remote journal first so every parent is available
	// before local revisions are replayed. Keep the old local journal intact.
	for _, ev := range remoteEvents {
		if err = m.append(link.Project, link.Brain, ev, false, true); err != nil {
			return nil, err
		}
	}
	replacements := map[string]string{}
	for _, ev := range local {
		if known, ok := remoteByRevision[ev.Revision]; ok {
			if !sameChange(known, ev) {
				return nil, errors.New("revision differs")
			}
			continue
		}
		if !allowed(link, ev.Kind) || unsafe(ev.Author+string(ev.Value)) {
			return nil, errors.New("local event is not shareable")
		}
		parentsChanged := false
		for i, parent := range ev.Parents {
			if replacement, ok := replacements[parent]; ok {
				ev.Parents[i] = replacement
				parentsChanged = true
			}
		}
		if ev.Origin == link.Replica && !parentsChanged {
			if _, err = m.db.ExecContext(ctx, "UPDATE brain_events SET pending=1 WHERE project=? AND brain=? AND revision=?", link.Project, link.Brain, ev.Revision); err != nil {
				return nil, err
			}
			continue
		}
		revision := uuid.NewString()
		replacements[ev.Revision] = revision
		ev.Revision = revision
		ev.Origin = link.Replica
		if err = m.append(link.Project, link.Brain, ev, true, true); err != nil {
			return nil, err
		}
	}
	if _, err = m.db.ExecContext(ctx, "UPDATE brain_links SET cursor=?,checkpoint=?,state='pending' WHERE project=? AND replica=?", cursor, checkpoint, link.Project, link.Replica); err != nil {
		return nil, err
	}
	current, err := m.link(link.Project)
	if err != nil {
		return nil, err
	}
	return m.syncOnce(ctx, current)
}
