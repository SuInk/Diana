package desktopctl

import (
	"context"
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"
)

// fakeBackend is an in-memory executor, so the adapter's safety contract is
// tested without a real cua-driver. Unset hooks return empty results.
type fakeBackend struct {
	windows  []WindowInfo
	scene    func() string
	elementz []Element
	sent     []Command
	targets  []*Element
}

func (f *fakeBackend) listWindows(context.Context) ([]WindowInfo, error) { return f.windows, nil }
func (f *fakeBackend) capture(_ context.Context, id, bundle string) (ScreenshotPayload, error) {
	data := ""
	if f.scene != nil {
		data = f.scene()
	}
	return ScreenshotPayload{WindowID: id, BundleID: bundle, Mime: "image/png", Data: data}, nil
}
func (f *fakeBackend) elements(context.Context, string, string) (ElementsPayload, error) {
	return ElementsPayload{Elements: f.elementz}, nil
}
func (f *fakeBackend) dispatch(_ context.Context, c Command, element *Element) (ActionResult, error) {
	f.sent = append(f.sent, c)
	f.targets = append(f.targets, element)
	return ActionResult{OK: true}, nil
}
func (f *fakeBackend) permissions(context.Context) (Permissions, error) { return Permissions{}, nil }
func (f *fakeBackend) requestPermissions(context.Context) (Permissions, error) {
	return Permissions{}, nil
}

func fakeAdapter(t *testing.T, backend *fakeBackend) *ProcessAdapter {
	t.Helper()
	if backend.scene == nil {
		still := scenePNG(t, 4, 4, nil)
		backend.scene = func() string { return still }
	}
	return newProcessAdapter(backend, "/fake/cua-driver")
}

func TestProcessAdapterInputAndIdentity(t *testing.T) {
	backend := &fakeBackend{}
	a := fakeAdapter(t, backend)
	ctx := context.Background()
	cmd := Command{WindowID: "42", ExpectedBundleID: "com.example.fixture", Text: "hello $(no-shell-expansion)"}
	shot, err := a.screenshot(ctx, cmd.WindowID, cmd.ExpectedBundleID)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Observation = shot.Observation
	got, err := a.TypeText(ctx, cmd)
	if err != nil || !got.OK || got.WindowID != "42" || got.BundleID != "com.example.fixture" {
		t.Fatalf("receipt=%+v err=%v", got, err)
	}
	if len(backend.sent) != 1 || backend.sent[0].Op != OpWindowType || backend.sent[0].Text != cmd.Text || backend.sent[0].ExpectedBundleID != "com.example.fixture" {
		t.Fatalf("dispatched %+v", backend.sent)
	}
}

func TestLocalProcessRefreshAndTrustedTarget(t *testing.T) {
	backend := &fakeBackend{windows: []WindowInfo{{ID: "42", AppName: "Fixture", BundleID: "com.example.fixture", Active: true}}}
	a := fakeAdapter(t, backend)
	ctx := context.Background()
	r := NewRegistry(ctx, nil)
	_, _ = r.SetPolicy(ctx, writePolicy())
	h := NewHub(r)
	defer h.CloseAll()
	c, _, err := h.AttachLocal(ctx, a, Hello{}, TokenInfo{})
	if err != nil {
		t.Fatal(err)
	}
	PublishWindows(c, nil)
	shot, err := a.screenshot(ctx, "42", "com.example.fixture")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Op: OpWindowType, WindowID: "42", ExpectedBundleID: "forged", Text: "hello", Observation: shot.Observation}
	if _, err = h.Dispatch(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	// 目标应用取自刚枚举的窗口清单，不信调用方传的 bundle。
	if len(backend.sent) != 1 || backend.sent[0].ExpectedBundleID != "com.example.fixture" {
		t.Fatalf("dispatched %+v", backend.sent)
	}
	c.SetTakeover(true, "test")
	if _, err = h.Dispatch(ctx, Command{Op: OpWindowType, WindowID: "42", Text: "hello"}); ErrorCode(err) != CodeTakeover {
		t.Fatal(err)
	}
}

func TestLocalServiceReconnectAndDisable(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(ctx, nil)
	h := NewHub(r)
	s := NewLocalService(h)
	s.adapter = &MockAdapter{}
	defer s.Close()
	s.Sync(ctx)
	if h.Ready() {
		t.Fatal("connected while disabled")
	}
	_, _ = r.SetPolicy(ctx, writePolicy())
	s.Sync(ctx)
	if !h.Ready() {
		t.Fatal("not connected")
	}
	h.CloseAll()
	s.Sync(ctx)
	if !h.Ready() {
		t.Fatal("did not reconnect")
	}
	_, _ = r.SetPolicy(ctx, Policy{})
	s.Sync(ctx)
	if len(h.Connections()) != 0 {
		t.Fatal("connection survives disable")
	}
}

func TestLocalTakeoverRejectsLateCommand(t *testing.T) {
	c := &LocalConn{Adapter: &MockAdapter{}}
	if err := c.Send(Frame{Type: FrameTakeover, Data: rawJSON(TakeoverPayload{Active: true})}); err != nil {
		t.Fatal(err)
	}
	err := c.Send(Frame{Type: FrameCommand, Op: OpWindowType})
	if ErrorCode(err) != CodeTakeover {
		t.Fatal(err)
	}
}

func TestJobCannotBypassConfirmationThroughPause(t *testing.T) {
	ctx := context.Background()
	m := NewJobManager(ctx, nil)
	j, err := m.Create(ctx, "test", "owner", "", JobBudget{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.WaitConfirm(ctx, j.ID, "human required"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Pause(ctx, j.ID, ""); err == nil {
		t.Fatal("confirmation can be cleared via pause")
	}
	if _, err = m.Resume(ctx, j.ID); err == nil {
		t.Fatal("confirmation can be cleared via resume")
	}
	if _, err = m.Confirm(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLocalRefreshRejectsReusedWindow(t *testing.T) {
	a := fakeAdapter(t, &fakeBackend{windows: []WindowInfo{{ID: "42", BundleID: "com.example.denied"}}})
	ctx := context.Background()
	r := NewRegistry(ctx, nil)
	p := writePolicy()
	p.AllowedApps = []string{"com.example.allowed"}
	_, _ = r.SetPolicy(ctx, p)
	h := NewHub(r)
	defer h.CloseAll()
	c, _, err := h.AttachLocal(ctx, a, Hello{}, TokenInfo{})
	if err != nil {
		t.Fatal(err)
	}
	PublishWindows(c, []WindowInfo{{ID: "42", BundleID: "com.example.allowed"}})
	_, err = h.Dispatch(ctx, Command{Op: OpWindowType, WindowID: "42", Text: "hello"})
	if err == nil || !strings.Contains(err.Error(), "42") {
		t.Fatal("stale allowed window was used", err)
	}
}

type blockedProcessAdapter struct {
	MockAdapter
	started chan struct{}
	stopped chan struct{}
}

func (a *blockedProcessAdapter) TypeText(ctx context.Context, c Command) (ActionResult, error) {
	close(a.started)
	<-ctx.Done()
	close(a.stopped)
	return ActionResult{}, ctx.Err()
}
func TestJobCancellationReachesLocalExecutor(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry(ctx, nil)
	_, _ = r.SetPolicy(ctx, writePolicy())
	h := NewHub(r)
	defer h.CloseAll()
	jobs := NewJobManager(ctx, nil)
	h.SetJobManager(jobs)
	a := &blockedProcessAdapter{MockAdapter: MockAdapter{Windows: []WindowInfo{{ID: "42", Active: true}}}, started: make(chan struct{}), stopped: make(chan struct{})}
	if _, _, err := h.AttachLocal(ctx, a, Hello{}, TokenInfo{}); err != nil {
		t.Fatal(err)
	}
	job, _ := jobs.Create(ctx, "test", "owner", "", JobBudget{})
	result := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(ctx, Command{Op: OpWindowType, WindowID: "42", Text: "test", JobID: job.ID})
		result <- err
	}()
	select {
	case <-a.started:
	case <-time.After(time.Second):
		t.Fatal("executor never started")
	}
	if _, err := jobs.Cancel(ctx, job.ID, "test cancellation"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.stopped:
	case <-time.After(time.Second):
		t.Fatal("executor was not cancelled")
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("cancelled dispatch succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("dispatch did not return")
	}
}

func TestRestartPreservesHumanConfirmation(t *testing.T) {
	ctx := context.Background()
	store := &memoryJobStore{}
	m := NewJobManager(ctx, store)
	job, _ := m.Create(ctx, "test", "owner", "", JobBudget{})
	_, _ = m.WaitConfirm(ctx, job.ID, "human required")
	restarted := NewJobManager(ctx, store)
	got, _ := restarted.Get(job.ID)
	if got.Status != JobWaitingConfirm {
		t.Fatalf("restart lost confirmation: %s", got.Status)
	}
	if _, err := restarted.Resume(ctx, job.ID); err == nil {
		t.Fatal("restart bypassed confirmation")
	}
}

func TestOldDispatchCannotUnbindNewCancellation(t *testing.T) {
	ctx := context.Background()
	m := NewJobManager(ctx, nil)
	job, _ := m.Create(ctx, "test", "owner", "", JobBudget{})
	_, _ = m.Start(ctx, job.ID)
	_, oldCancel := context.WithCancel(ctx)
	defer oldCancel()
	m.BindCancel(job.ID, "old", oldCancel)
	newCtx, newCancel := context.WithCancel(ctx)
	defer newCancel()
	m.BindCancel(job.ID, "new", newCancel)
	m.UnbindCancel(job.ID, "old")
	_, _ = m.Cancel(ctx, job.ID, "cancel new")
	if newCtx.Err() == nil {
		t.Fatal("old completion removed the current cancellation")
	}
}

func TestDesktopStopSurvivesReconnectRestartAndPolicyChange(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	reg := NewRegistry(ctx, store)
	_, _ = reg.SetPolicy(ctx, writePolicy())
	hub := NewHub(reg)
	defer hub.CloseAll()
	local := NewLocalService(hub)
	local.adapter = &MockAdapter{}
	local.Sync(ctx)
	if err := hub.SetTakeover(ctx, true, "human"); err != nil {
		t.Fatal(err)
	}
	local.Close()
	local.Sync(ctx)
	if hub.Ready() {
		t.Fatal("reconnect released stop")
	}
	_, _ = reg.SetPolicy(ctx, writePolicy())
	restarted := NewRegistry(ctx, store)
	if !restarted.EmergencyStop() {
		t.Fatal("restart or policy edit released stop")
	}
	if _, err := hub.Dispatch(ctx, Command{Op: OpWindowsList}); ErrorCode(err) != CodeTakeover {
		t.Fatal(err)
	}
	if err := hub.SetTakeover(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	if !hub.Ready() {
		t.Fatal("explicit release failed")
	}
}

func TestProcessRejectsStaleAndConsumedObservation(t *testing.T) {
	ctx := context.Background()
	before := scenePNG(t, 40, 40, nil)
	changed := scenePNG(t, 40, 40, func(img *image.RGBA) { fill(img, 0, 0, 40, 40, color.RGBA{0, 0, 0, 255}) })
	scene := before
	a := fakeAdapter(t, &fakeBackend{scene: func() string { return scene }})
	shot, err := a.screenshot(ctx, "42", "app")
	if err != nil {
		t.Fatal(err)
	}
	c := Command{WindowID: "42", ExpectedBundleID: "app", Text: "hello", Observation: shot.Observation}
	scene = changed
	if _, err = a.TypeText(ctx, c); ErrorCode(err) != CodeStaleObservation {
		t.Fatal(err)
	}
	shot, err = a.screenshot(ctx, "42", "app")
	if err != nil {
		t.Fatal(err)
	}
	c.Observation = shot.Observation
	got, err := a.TypeText(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NeedsVerification || got.Evidence == nil || got.Observation == 0 {
		t.Fatalf("missing verification evidence: %+v", got)
	}
	if _, err = a.TypeText(ctx, c); ErrorCode(err) != CodeStaleObservation {
		t.Fatal("consumed observation replayed", err)
	}
}

func TestProcessCancelledSequenceWaitDoesNotLeakGate(t *testing.T) {
	a := fakeAdapter(t, &fakeBackend{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.lockSequence(ctx); err == nil {
		t.Fatal("cancelled lock succeeded")
	}
	next, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := a.lockSequence(next); err != nil {
		t.Fatal(err)
	}
	a.unlockSequence()
}

func TestProcessElementsScrollAndApprovalExpiry(t *testing.T) {
	ctx := context.Background()
	backend := &fakeBackend{elementz: []Element{{ID: "0.1", Role: "AXButton", Label: "Test", Enabled: true, X: 2, Y: 3, Width: 20, Height: 20}}}
	a := fakeAdapter(t, backend)
	elements, err := a.Elements(ctx, Command{WindowID: "42", ExpectedBundleID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	c := Command{Op: OpWindowClick, WindowID: "42", ExpectedBundleID: "app", ElementID: "0.1", Observation: elements.Observation}
	if _, err = a.Click(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(backend.targets) != 1 || backend.targets[0] == nil || backend.targets[0].ID != "0.1" {
		t.Fatalf("element click target = %+v", backend.targets)
	}
	shot, err := a.screenshot(ctx, "42", "app")
	if err != nil {
		t.Fatal(err)
	}
	x, y := 10.0, 12.0
	c = Command{Op: OpWindowScroll, WindowID: "42", ExpectedBundleID: "app", X: &x, Y: &y, DeltaY: 200, Observation: shot.Observation}
	if _, err = a.Scroll(ctx, c); err != nil {
		t.Fatal(err)
	}
	if sent := backend.sent[len(backend.sent)-1]; sent.Op != OpWindowScroll || *sent.X != 10 || *sent.Y != 12 || sent.DeltaX != 0 || sent.DeltaY != 200 {
		t.Fatalf("scroll dispatched %+v", sent)
	}
	// An observation older than two minutes is rejected; the agent looks again.
	shot, err = a.screenshot(ctx, "42", "app")
	if err != nil {
		t.Fatal(err)
	}
	c.Observation = shot.Observation
	old := a.observations[c.Observation]
	old.at = time.Now().Add(-3 * time.Minute)
	a.observations[c.Observation] = old
	if _, err = a.Scroll(ctx, c); ErrorCode(err) != CodeStaleObservation {
		t.Fatal("expired observation accepted", err)
	}
}

func TestDesktopAuditOmitsRawTextAndPixels(t *testing.T) {
	c := Command{Op: OpWindowType, Text: "sensitive draft"}
	if strings.Contains(string(auditCommand(c)), c.Text) {
		t.Fatal("typed text persisted")
	}
	data := rawJSON(ActionResult{OK: true, Evidence: &ScreenshotPayload{Data: "private-pixels", Observation: 42}})
	audit := string(auditResult(c.Op, data))
	if strings.Contains(audit, "private-pixels") || !strings.Contains(audit, "image_sha256") {
		t.Fatal(audit)
	}
}

func TestTakeoverInvalidatesObservation(t *testing.T) {
	ctx := context.Background()
	a := fakeAdapter(t, &fakeBackend{windows: []WindowInfo{{ID: "42", BundleID: "app", Active: true}}})
	reg := NewRegistry(ctx, nil)
	_, _ = reg.SetPolicy(ctx, writePolicy())
	hub := NewHub(reg)
	defer hub.CloseAll()
	c, _, err := hub.AttachLocal(ctx, a, Hello{}, TokenInfo{})
	if err != nil {
		t.Fatal(err)
	}
	shot, err := a.screenshot(ctx, "42", "app")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{WindowID: "42", ExpectedBundleID: "app", Text: "hello", Observation: shot.Observation}
	c.SetTakeover(true, "human")
	c.SetTakeover(false, "")
	// After the human hands the desktop back, the agent must look again.
	if _, err = a.TypeText(ctx, cmd); ErrorCode(err) != CodeStaleObservation {
		t.Fatal("observation survived takeover", err)
	}
}

type stopFailStore struct {
	memoryStore
	fail bool
}

func (s *stopFailStore) SaveDesktopControl(ctx context.Context, doc Document) error {
	if s.fail {
		return errors.New("disk failure")
	}
	return s.memoryStore.SaveDesktopControl(ctx, doc)
}
func TestFailedPersistenceCannotReleaseStop(t *testing.T) {
	ctx := context.Background()
	store := &stopFailStore{}
	reg := NewRegistry(ctx, store)
	if err := reg.setEmergencyStop(ctx, true); err != nil {
		t.Fatal(err)
	}
	store.fail = true
	if err := reg.setEmergencyStop(ctx, false); err == nil {
		t.Fatal("expected persistence failure")
	}
	if !reg.EmergencyStop() {
		t.Fatal("failed persistence released in-memory stop")
	}
	if !NewRegistry(ctx, store).EmergencyStop() {
		t.Fatal("failed persistence released durable stop")
	}
}
