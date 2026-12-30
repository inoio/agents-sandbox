package vm

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

// TestListSandboxesPopulatesInfo pins the fields a listed VM carries: name,
// status, image, labels, and its raw created/updated times.
func TestListSandboxesPopulatesInfo(t *testing.T) {
	now := time.Date(2026, 8, 17, 10, 30, 0, 0, time.UTC)
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{
			Name_:      "agents-sandbox-vm-abc",
			Status_:    msb.SandboxStatusRunning,
			CreatedAt_: now,
			UpdatedAt_: now.Add(time.Hour),
			Cfg: &msb.SandboxConfig{
				Image:  "agents-sandbox/runner:latest",
				Labels: map[string]string{naming.LabelProject: "proj"},
			},
		},
	}
	msbtest.WithMsbMock(t, mock)

	got, err := ListSandboxes(context.Background(), ListOption{})
	if err != nil {
		t.Fatalf("ListSandboxes() error = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListSandboxes() got %d infos, want 1", len(got))
	}
	info := got[0]
	if info.Name != "agents-sandbox-vm-abc" || info.Status != msb.SandboxStatusRunning ||
		info.Image != "agents-sandbox/runner:latest" {
		t.Errorf("name/status/image = %q/%q/%q", info.Name, info.Status, info.Image)
	}
	if info.Labels[naming.LabelProject] != "proj" {
		t.Errorf("Labels = %+v, want the project label", info.Labels)
	}
	if !info.CreatedAt.Equal(now) || !info.UpdatedAt.Equal(now.Add(time.Hour)) {
		t.Errorf("times = %v, %v", info.CreatedAt, info.UpdatedAt)
	}
}

// TestListSandboxesFiltersAndLimits pins the status filter (running only or
// stopped only, running winning when both are set; starting, draining, created
// and crashed VMs match neither) and the limit, which truncates but never
// slices past the result.
func TestListSandboxesFiltersAndLimits(t *testing.T) {
	sandboxes := []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{Name_: "running", Status_: msb.SandboxStatusRunning},
		&msbtest.MockSandboxHandle{Name_: "stopped", Status_: msb.SandboxStatusStopped},
		&msbtest.MockSandboxHandle{Name_: "starting", Status_: msb.SandboxStatusStarting},
		&msbtest.MockSandboxHandle{Name_: "draining", Status_: msb.SandboxStatusDraining},
		&msbtest.MockSandboxHandle{Name_: "created", Status_: msb.SandboxStatusCreated},
		&msbtest.MockSandboxHandle{Name_: "crashed", Status_: msb.SandboxStatusCrashed},
	}
	all := []string{"running", "stopped", "starting", "draining", "created", "crashed"}
	cases := []struct {
		name string
		opt  ListOption
		want []string
	}{
		{name: "no filter", want: all},
		{name: "running only", opt: ListOption{RunningOnly: true}, want: []string{"running"}},
		{name: "stopped only", opt: ListOption{StoppedOnly: true}, want: []string{"stopped"}},
		{name: "both", opt: ListOption{RunningOnly: true, StoppedOnly: true}, want: []string{"running"}},
		{name: "limit", opt: ListOption{Limit: intPtr(2)}, want: []string{"running", "stopped"}},
		{name: "limit above the count", opt: ListOption{Limit: intPtr(10)}, want: all},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: sandboxes})

			infos, err := ListSandboxes(context.Background(), tc.opt)
			if err != nil {
				t.Fatalf("ListSandboxes: %v", err)
			}
			var got []string
			for _, info := range infos {
				got = append(got, info.Name)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("listed %v, want %v (-want +got):\n%s", got, tc.want, diff)
			}
		})
	}
}

func TestListSandboxesLabelsForwarded(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = nil
	var captured map[string]string
	mock.ListSandboxesFn = func(_ context.Context, labels map[string]string) ([]msb.SandboxHandle, error) {
		captured = labels
		return mock.Sandboxes, nil
	}
	msbtest.WithMsbMock(t, mock)

	if _, err := ListSandboxes(context.Background(), ListOption{Labels: map[string]string{"k": "v"}}); err != nil {
		t.Fatalf("ListSandboxes: %v", err)
	}
	if captured == nil || captured["k"] != "v" {
		t.Errorf("expected labels forwarded to msb, got %+v", captured)
	}
}

// TestListSandboxesHidesTaskSandboxesBothSchemes pins that a task sandbox is left
// out of the default listing whichever naming scheme or label marks it, and that
// the filter skips them rather than stopping: the project VM is listed after them.
func TestListSandboxesHidesTaskSandboxesBothSchemes(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{
			Name_:   "myproj-1mjusbm3wikhb0-opencode-1729000000000000000",
			Status_: msb.SandboxStatusRunning,
		},
		&msbtest.MockSandboxHandle{Name_: "agents-sandbox-task-x-1729", Status_: msb.SandboxStatusRunning},
		&msbtest.MockSandboxHandle{
			Name_:   "labelled-prefill",
			Status_: msb.SandboxStatusRunning,
			Cfg:     &msb.SandboxConfig{Labels: map[string]string{naming.LabelTask: "1"}},
		},
		&msbtest.MockSandboxHandle{Name_: "myproj-1mjusbm3wikhb0-opencode", Status_: msb.SandboxStatusRunning},
	}
	msbtest.WithMsbMock(t, mock)

	infos, err := ListSandboxes(context.Background(), ListOption{})
	if err != nil {
		t.Fatalf("ListSandboxes: %v", err)
	}
	if len(infos) != 1 || infos[0].Name != "myproj-1mjusbm3wikhb0-opencode" {
		t.Errorf("expected only the project VM, got %+v", infos)
	}
}

// TestListSandboxesIncludesTasksWhenAsked pins the sweep's escape hatch: a
// sandbox whose only task signal is its name — the unlabelled shape an older
// generation created — is listed on request, so a maintenance sweep can enumerate
// every sandbox that pins a volume.
func TestListSandboxesIncludesTasksWhenAsked(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []msb.SandboxHandle{
		&msbtest.MockSandboxHandle{
			Name_:   "agents-sandbox-task-proj-opencode-1729000000000000000",
			Status_: msb.SandboxStatusRunning,
		},
		&msbtest.MockSandboxHandle{Name_: "proj-1mjusbm3wikhb0-opencode", Status_: msb.SandboxStatusRunning},
	}
	msbtest.WithMsbMock(t, mock)

	infos, err := ListSandboxes(context.Background(), ListOption{IncludeTasks: true})
	if err != nil {
		t.Fatalf("ListSandboxes: %v", err)
	}
	if len(infos) != 2 || infos[0].Name != "agents-sandbox-task-proj-opencode-1729000000000000000" {
		t.Errorf("include-tasks listing = %+v, want the pre-label task sandbox too", infos)
	}
}

// TestListSandboxesWrapsListError pins the list-error wrap: the SDK's cause is
// preserved.
func TestListSandboxesWrapsListError(t *testing.T) {
	sentinel := errors.New("list boom")
	mock := &msbtest.MockMsbClient{
		ListSandboxesFn: func(context.Context, map[string]string) ([]msb.SandboxHandle, error) {
			return nil, sentinel
		},
	}
	msbtest.WithMsbMock(t, mock)

	_, err := ListSandboxes(context.Background(), ListOption{})
	if err == nil {
		t.Fatal("expected a list failure to abort")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want it to wrap the list cause", err)
	}
}

func intPtr(n uint32) *uint32 { return new(n) }

type readOnlySandboxSeed struct {
	name, status string
	labels       map[string]string
}

func seedSandboxCatalog(t *testing.T, sandboxes []readOnlySandboxSeed) {
	t.Helper()
	databasePath := filepath.Join(configpaths.MSBHome(), "db", "msb.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatalf("create catalog directory: %v", err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open seeded catalog: %v", err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range []string{
		`CREATE TABLE sandbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			config TEXT NOT NULL,
			status TEXT NOT NULL,
			created_at TEXT,
			updated_at TEXT
		)`,
		`CREATE TABLE sandbox_labels (
			sandbox_id INTEGER NOT NULL,
			key TEXT NOT NULL,
			value TEXT NOT NULL,
			PRIMARY KEY (sandbox_id, key)
		)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("create catalog table: %v", err)
		}
	}
	for _, sandbox := range sandboxes {
		result, err := db.Exec(
			`INSERT INTO sandbox (name, config, status, created_at, updated_at)
			 VALUES (?, '{}', ?, '2026-12-01 00:00:00', '2026-12-02 03:04:05')`,
			sandbox.name,
			sandbox.status,
		)
		if err != nil {
			t.Fatalf("insert sandbox %q: %v", sandbox.name, err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatalf("sandbox id: %v", err)
		}
		for key, value := range sandbox.labels {
			if _, err := db.Exec(
				`INSERT INTO sandbox_labels (sandbox_id, key, value) VALUES (?, ?, ?)`,
				id,
				key,
				value,
			); err != nil {
				t.Fatalf("insert sandbox label: %v", err)
			}
		}
	}
}

func TestListSandboxesReadOnlyMissingCatalogIsEmpty(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	result, err := ListSandboxesReadOnly(context.Background(), ListOption{})
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly() error = %v", err)
	}
	if result != nil {
		t.Errorf("ListSandboxesReadOnly() = %+v, want nil", result)
	}
}

func TestListSandboxesReadOnlyReadsPrivateCatalog(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	projectName := "agents-sandbox-vm-proj-1mjusbm3wikhb0"
	taskName := "agents-sandbox-task-proj-1mjusbm3wikhb0-opencode-1729"
	seedSandboxCatalog(t, []readOnlySandboxSeed{
		{
			name:   projectName,
			status: "Running",
			labels: map[string]string{
				naming.LabelType:  naming.SandboxTypeProject,
				naming.LabelSlug:  "proj-1mjusbm3wikhb0",
				naming.LabelAgent: "opencode",
			},
		},
		{
			name:   taskName,
			status: "Stopped",
			labels: map[string]string{
				naming.LabelType:  naming.SandboxTypeTask,
				naming.LabelSlug:  "proj-1mjusbm3wikhb0",
				naming.LabelAgent: "opencode",
			},
		},
	})

	infos, err := ListSandboxesReadOnly(context.Background(), ListOption{})
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly() error = %v", err)
	}
	if len(infos) != 1 || infos[0].Name != projectName {
		t.Fatalf("default listing = %+v, want only the project VM", infos)
	}
	info := infos[0]
	if info.Status != msb.SandboxStatusRunning {
		t.Errorf("Status = %q, want running", info.Status)
	}
	if info.Labels[naming.LabelSlug] != "proj-1mjusbm3wikhb0" {
		t.Errorf("Labels = %+v, want catalog labels", info.Labels)
	}
	if got := info.CreatedAt.Format("2006-01-02 15:04:05"); got != "2026-12-01 00:00:00" {
		t.Errorf("CreatedAt = %q, want catalog timestamp", got)
	}
	if got := info.UpdatedAt.Format("2006-01-02 15:04:05"); got != "2026-12-02 03:04:05" {
		t.Errorf("UpdatedAt = %q, want catalog timestamp", got)
	}

	withTasks, err := ListSandboxesReadOnly(context.Background(), ListOption{IncludeTasks: true})
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly(IncludeTasks) error = %v", err)
	}
	var names []string
	for _, item := range withTasks {
		names = append(names, item.Name)
	}
	slices.Sort(names)
	want := []string{projectName, taskName}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("include-tasks names = %v, want %v", names, want)
	}

	limited, err := ListSandboxesReadOnly(context.Background(), ListOption{Limit: intPtr(1)})
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly(Limit) error = %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("limited listing = %+v, want one entry", limited)
	}
	filtered, err := ListSandboxesReadOnly(
		context.Background(),
		ListOption{RunningOnly: true, Labels: map[string]string{naming.LabelAgent: "opencode"}},
	)
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly(filter) error = %v", err)
	}
	if len(filtered) != 1 || filtered[0].Name != projectName {
		t.Errorf("filtered listing = %+v, want only the running project VM", filtered)
	}
	unmatched, err := ListSandboxesReadOnly(
		context.Background(),
		ListOption{Labels: map[string]string{naming.LabelAgent: "codex"}},
	)
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly(unmatched labels) error = %v", err)
	}
	if len(unmatched) != 0 {
		t.Errorf("unmatched labels listing = %+v, want empty", unmatched)
	}
}

func TestListSandboxesReadOnlyPropagatesCatalogError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	databasePath := filepath.Join(configpaths.MSBHome(), "db", "msb.db")
	if err := os.MkdirAll(databasePath, 0o700); err != nil {
		t.Fatalf("create directory at catalog path: %v", err)
	}
	result, err := ListSandboxesReadOnly(context.Background(), ListOption{})
	if err == nil {
		t.Fatal("ListSandboxesReadOnly() error = nil, want catalog error")
	}
	if !strings.Contains(err.Error(), "list sandboxes:") {
		t.Errorf("ListSandboxesReadOnly() error = %v, want list sandboxes wrap", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ListSandboxesReadOnly() error = %v, want wrapped catalog cause", err)
	}
	if result != nil {
		t.Errorf("ListSandboxesReadOnly() = %+v, want nil", result)
	}
}

func TestListSandboxesReadOnlyContinuesAfterLabelMismatch(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	rejectedName := "agents-sandbox-vm-aaa-rejected"
	wantedName := "agents-sandbox-vm-zzz-wanted"
	seedSandboxCatalog(t, []readOnlySandboxSeed{
		{
			name:   rejectedName,
			status: "Running",
			labels: map[string]string{
				naming.LabelType:  naming.SandboxTypeProject,
				naming.LabelSlug:  "rejected-1mjusbm3wikhb0",
				naming.LabelAgent: "codex",
			},
		},
		{
			name:   wantedName,
			status: "Running",
			labels: map[string]string{
				naming.LabelType:  naming.SandboxTypeProject,
				naming.LabelSlug:  "wanted-1mjusbm3wikhb0",
				naming.LabelAgent: "opencode",
			},
		},
	})

	infos, err := ListSandboxesReadOnly(
		context.Background(),
		ListOption{Labels: map[string]string{naming.LabelAgent: "opencode"}},
	)
	if err != nil {
		t.Fatalf("ListSandboxesReadOnly() error = %v", err)
	}
	if len(infos) != 1 || infos[0].Name != wantedName {
		t.Errorf("filtered listing = %+v, want only %s after the rejected row", infos, wantedName)
	}
}
