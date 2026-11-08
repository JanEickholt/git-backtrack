package tui

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func TestAuthorCompletionCandidatesUseRecentUniqueAuthors(t *testing.T) {
	commits := []gitops.CommitInfo{
		{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
		{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
		{AuthorName: "Jane Doe", AuthorEmail: "jane@work.example"},
		{AuthorName: "Alice", AuthorEmail: "alice@example.com"},
	}

	got := authorCompletionCandidates(commits, authorCompletionName, "ja", 5)
	want := []string{"Jane Doe", "Jan Eickholt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("name candidates = %#v, want %#v", got, want)
	}

	got = authorCompletionCandidates(commits, authorCompletionEmail, "work", 5)
	want = []string{"jane@work.example"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("email candidates = %#v, want %#v", got, want)
	}
}

func TestHandleEditKeyAcceptsAuthorCompletion(t *testing.T) {
	m := Model{
		commits: []gitops.CommitInfo{
			{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
			{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
		},
		keys:        defaultKeyMap(),
		focusField:  FieldName,
		editFields:  make([]textinput.Model, int(Message)),
		completeIdx: noCompletionIndex,
	}
	for i := range m.editFields {
		m.editFields[i] = textinput.New()
	}
	m.editFields[FieldName].SetValue("ja")

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = updated.(Model)
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = updated.(Model)
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyCtrlY})
	m = updated.(Model)

	if got := m.editFields[FieldName].Value(); got != "Jan Eickholt" {
		t.Fatalf("accepted completion = %q, want %q", got, "Jan Eickholt")
	}
}

func TestHandleBatchEditKeyAcceptsEmailCompletion(t *testing.T) {
	m := Model{
		commits: []gitops.CommitInfo{
			{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
			{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
		},
		keys:        defaultKeyMap(),
		batchFocus:  1,
		batchFields: make([]textinput.Model, 5),
	}
	for i := range m.batchFields {
		m.batchFields[i] = textinput.New()
	}
	m.batchFields[1].SetValue("jan@")

	updated, _ := m.handleBatchEditKey(tea.KeyMsg{Type: tea.KeyCtrlY})
	m = updated.(Model)

	if got := m.batchFields[1].Value(); got != "jan@example.com" {
		t.Fatalf("accepted batch completion = %q, want %q", got, "jan@example.com")
	}
}

func TestHandleEditKeyEnterAcceptsSelectedCompletion(t *testing.T) {
	m := Model{
		state: ViewEdit,
		commits: []gitops.CommitInfo{
			{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
			{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
		},
		keys:        defaultKeyMap(),
		focusField:  FieldName,
		editFields:  make([]textinput.Model, int(Message)),
		completeIdx: noCompletionIndex,
	}
	for i := range m.editFields {
		m.editFields[i] = textinput.New()
	}
	m.editFields[FieldName].SetValue("ja")

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)

	if got := m.editFields[FieldName].Value(); got != "Jane Doe" {
		t.Fatalf("accepted completion = %q, want %q", got, "Jane Doe")
	}
	if m.state != ViewEdit {
		t.Fatalf("state = %v, want ViewEdit", m.state)
	}
}

func TestHandleEditKeyEnterSavesWhenNoCompletionSelected(t *testing.T) {
	hash := plumbing.NewHash("1111111111111111111111111111111111111111")
	m := Model{
		state:           ViewEdit,
		keys:            defaultKeyMap(),
		editingCommit:   &gitops.CommitInfo{Hash: hash, AuthorName: "Jan", AuthorEmail: "jan@example.com", AuthorDate: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), Message: "old"},
		editMap:         make(map[string]*gitops.ForgeChange),
		selectedCommits: make(map[string]bool),
		focusField:      FieldName,
		editFields:      make([]textinput.Model, int(Message)),
		completeIdx:     noCompletionIndex,
	}
	prefillEditFields(&m)
	m.editFields[FieldName].SetValue("new author")

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)

	if m.state != ViewList {
		t.Fatalf("state = %v, want ViewList", m.state)
	}
	if len(m.editQueue) != 1 || m.editQueue[0].NewAuthor == nil || m.editQueue[0].NewAuthor.Name != "new author" || m.editQueue[0].NewDate != nil {
		t.Fatalf("editQueue = %+v, want only an author change", m.editQueue)
	}
}

// prefillEditFields fills the edit fields the way initEditFields does.
func prefillEditFields(m *Model) {
	for i := range m.editFields {
		m.editFields[i] = textinput.New()
	}
	m.messageField = textarea.New()
	commit := m.editingCommit
	m.editFields[FieldName].SetValue(commit.AuthorName)
	m.editFields[Email].SetValue(commit.AuthorEmail)
	m.editFields[Date].SetValue(commit.AuthorDate.Format("2006-01-02"))
	m.editFields[Time].SetValue(commit.AuthorDate.Format("15:04:05"))
	m.messageField.SetValue(displayCommitMessage(commit.Message))
}

// Input that cannot be saved keeps the edit screen open with the reason
// instead of queueing a different change than the one typed.
func TestHandleEditKeyRefusesInvalidInput(t *testing.T) {
	hash := plumbing.NewHash("1111111111111111111111111111111111111111")
	for _, tc := range []struct {
		field EditField
		value string
		want  string
	}{
		{Date, "2026-13-45", "invalid date"},
		{FieldName, "Bad <Name>", "contains <"},
		{Email, "", "email is empty"},
		{CommitterDate, "yesterday", "invalid committer date"},
		{Date, "1969-12-30", "before 1970"},
		{CommitterDate, "1969-12-30 12:00:00", "before 1970"},
	} {
		m := Model{
			state:           ViewEdit,
			keys:            defaultKeyMap(),
			editingCommit:   &gitops.CommitInfo{Hash: hash, AuthorName: "Jan", AuthorEmail: "jan@example.com", AuthorDate: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), Message: "old"},
			editMap:         make(map[string]*gitops.ForgeChange),
			selectedCommits: make(map[string]bool),
			focusField:      Date,
			editFields:      make([]textinput.Model, int(Message)),
			completeIdx:     noCompletionIndex,
		}
		prefillEditFields(&m)
		m.editFields[tc.field].SetValue(tc.value)

		updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if m.state != ViewEdit || len(m.editQueue) != 0 || !strings.Contains(m.editErr, tc.want) {
			t.Fatalf("%q: state %v queue %+v err %q, want to stay in edit with %q", tc.value, m.state, m.editQueue, m.editErr, tc.want)
		}
		if !strings.Contains(m.renderEditView(), "Cannot save") {
			t.Fatalf("%q: edit view does not show the error", tc.value)
		}
	}
}

func TestHandleEditKeyLeftRightNavigatesCompletions(t *testing.T) {
	m := Model{
		commits: []gitops.CommitInfo{
			{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
			{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
			{AuthorName: "Jack", AuthorEmail: "jack@example.com"},
		},
		keys:        defaultKeyMap(),
		focusField:  FieldName,
		editFields:  make([]textinput.Model, int(Message)),
		completeIdx: noCompletionIndex,
	}
	for i := range m.editFields {
		m.editFields[i] = textinput.New()
	}
	m.editFields[FieldName].SetValue("ja")

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if m.completeIdx != 0 {
		t.Fatalf("completeIdx after right = %d, want 0", m.completeIdx)
	}
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if m.completeIdx != 1 {
		t.Fatalf("completeIdx after second right = %d, want 1", m.completeIdx)
	}
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyLeft})
	m = updated.(Model)
	if m.completeIdx != 0 {
		t.Fatalf("completeIdx after left = %d, want 0", m.completeIdx)
	}
	updated, _ = m.handleEditKey(tea.KeyMsg{Type: tea.KeyLeft})
	m = updated.(Model)
	if m.completeIdx != 2 {
		t.Fatalf("completeIdx after wrap left = %d, want 2", m.completeIdx)
	}
	_ = updated
}

func TestHandleEditKeyShiftEnterNextField(t *testing.T) {
	m := Model{
		keys:        defaultKeyMap(),
		focusField:  FieldName,
		editFields:  make([]textinput.Model, int(Message)),
		completeIdx: noCompletionIndex,
	}
	for i := range m.editFields {
		m.editFields[i] = textinput.New()
	}
	m.editFields[FieldName].Focus()

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("shift+enter")})
	m = updated.(Model)

	if m.focusField != Email {
		t.Fatalf("focusField = %v, want Email", m.focusField)
	}
}

func TestHandleBatchEditKeyShiftEnterNextField(t *testing.T) {
	m := Model{
		keys:        defaultKeyMap(),
		batchFocus:  0,
		batchFields: make([]textinput.Model, 5),
	}
	for i := range m.batchFields {
		m.batchFields[i] = textinput.New()
	}
	m.batchFields[0].Focus()

	updated, _ := m.handleBatchEditKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("shift+enter")})
	m = updated.(Model)

	if m.batchFocus != 1 {
		t.Fatalf("batchFocus = %d, want 1", m.batchFocus)
	}
}

func TestHandleBatchEditKeyEnterAcceptsSelectedCompletion(t *testing.T) {
	m := Model{
		commits: []gitops.CommitInfo{
			{AuthorName: "Jane Doe", AuthorEmail: "jane@example.com"},
			{AuthorName: "Jan Eickholt", AuthorEmail: "jan@example.com"},
		},
		keys:        defaultKeyMap(),
		batchFocus:  1,
		batchFields: make([]textinput.Model, 5),
		completeIdx: noCompletionIndex,
	}
	for i := range m.batchFields {
		m.batchFields[i] = textinput.New()
	}
	m.batchFields[1].SetValue("jan@")

	updated, _ := m.handleBatchEditKey(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	updated, _ = m.handleBatchEditKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)

	if got := m.batchFields[1].Value(); got != "jan@example.com" {
		t.Fatalf("accepted batch completion = %q, want %q", got, "jan@example.com")
	}
}

// The committer date field is optional: empty leaves it to the engine, a
// value sets it explicitly.
func TestHandleEditKeySetsExplicitCommitterDate(t *testing.T) {
	hash := plumbing.NewHash("1111111111111111111111111111111111111111")
	m := Model{
		state:           ViewEdit,
		keys:            defaultKeyMap(),
		editingCommit:   &gitops.CommitInfo{Hash: hash, AuthorName: "Jan", AuthorEmail: "jan@example.com", AuthorDate: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), Message: "old"},
		editMap:         make(map[string]*gitops.ForgeChange),
		selectedCommits: make(map[string]bool),
		focusField:      CommitterDate,
		editFields:      make([]textinput.Model, int(Message)),
		completeIdx:     noCompletionIndex,
	}
	prefillEditFields(&m)
	m.editFields[CommitterDate].SetValue("2024-01-03 10:00:00")
	editing := m.editingCommit

	updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	want := time.Date(2024, 1, 3, 10, 0, 0, 0, time.UTC) // the commit's zone
	if len(m.editQueue) != 1 || m.editQueue[0].NewCommitterDate == nil || !m.editQueue[0].NewCommitterDate.Equal(want) || m.editQueue[0].NewDate != nil {
		t.Fatalf("editQueue = %+v, want only the committer date %s", m.editQueue, want)
	}

	m.editingCommit = editing
	m.initEditFields()
	if got := m.editFields[CommitterDate].Value(); got != "2024-01-03 10:00:00" {
		t.Fatalf("reopened edit shows committer date %q, want the queued one", got)
	}
}

// Dates are edited in the commit's own time zone, so an edit made on a
// machine in another zone keeps the commit's offset.
func TestEditKeepsCommitTimeZone(t *testing.T) {
	oldLocal := time.Local
	t.Cleanup(func() { time.Local = oldLocal })
	time.Local = time.FixedZone("machine", 60*60)
	newYork := time.FixedZone("", -5*60*60)
	hash := plumbing.NewHash("1111111111111111111111111111111111111111")
	m := Model{
		state:           ViewEdit,
		keys:            defaultKeyMap(),
		editingCommit:   &gitops.CommitInfo{Hash: hash, AuthorName: "Jan", AuthorEmail: "jan@example.com", AuthorDate: time.Date(2024, 1, 2, 3, 4, 5, 0, newYork), Message: "old"},
		editMap:         make(map[string]*gitops.ForgeChange),
		selectedCommits: make(map[string]bool),
	}
	m.initEditFields()
	if got := m.editFields[Time].Value(); got != "03:04:05" {
		t.Fatalf("time field = %q, want the commit's own 03:04:05", got)
	}
	m.editFields[Time].SetValue("12:00:00")

	change, err := m.buildForgeChange()
	if err != nil {
		t.Fatal(err)
	}
	if change.NewDate == nil || change.NewDate.Format(time.RFC3339) != "2024-01-02T12:00:00-05:00" {
		t.Fatalf("new date = %v, want 2024-01-02T12:00:00-05:00", change.NewDate)
	}
}
