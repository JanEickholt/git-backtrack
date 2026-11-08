package tui

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

type ViewState int

const (
	ViewList ViewState = iota
	ViewEdit
	ViewBatchEdit
	ViewConfirm
	ViewResult
	ViewBranch
	ViewSettings
	ViewAuthSettings
	ViewBackupRestore
)

type SettingItem int

const (
	SettingOverviewMode SettingItem = iota
	SettingGraphOrder
	SettingTimezone
	SettingEmail
	SettingLineDiffs
	SettingAllowUnsigned
	SettingAuthKeys
	settingCount
)

type EditField int

const (
	FieldName EditField = iota
	Email
	Date
	Time
	CommitterDate
	Message
	editFieldCount
)

type Model struct {
	state           ViewState
	repo            *gitops.Repository
	commits         []gitops.CommitInfo
	authorHistory   []gitops.CommitInfo
	graph           *gitops.Graph
	editQueue       []gitops.ForgeChange
	editMap         map[string]*gitops.ForgeChange
	undoStack       [][]gitops.ForgeChange
	selectedCommits map[string]bool
	scrollOffset    int
	settingsIndex   int

	editingCommit *gitops.CommitInfo
	editFields    []textinput.Model
	messageField  textarea.Model
	focusField    EditField

	batchFields []textinput.Model
	batchFocus  int
	completeIdx int

	authFields []textinput.Model
	authFocus  int
	authEmails []string
	authEmail  int

	// plan is the rewrite computed when the confirm screen opens; planErr
	// explains why the queued changes cannot be applied.
	plan    *gitops.RewritePlan
	planErr error
	result  *gitops.RewriteResult
	err     error
	list    list.Model
	help    help.Model
	width   int
	height  int
	keys    keyMap
	options Options

	pushAccounts []gitops.PushAccount
	pushIndex    int
	pushStatus   string
	revertStatus string
	// editErr explains why the edit screen refused to save.
	editErr     string
	backups     []string
	backupIndex int
	// restorePlan is the restore waiting for confirmation, nil while the
	// backup is still being chosen.
	restorePlan *gitops.RestorePlan

	currentBranch string
	branchList    list.Model
}

type Options struct {
	CleanView     bool
	PlainView     bool
	ShowTimezone  bool
	ShowEmail     bool
	HideLineDiffs bool
	GraphOrder    gitops.GraphOrder
	// AllowUnsigned leaves commits unsigned when signing is required but no
	// key exists for their author, instead of refusing the rewrite.
	AllowUnsigned bool
}

type authorHistoryLoadedMsg struct {
	branch  string
	commits []gitops.CommitInfo
}

type lineStatsBatchLoadedMsg struct {
	branch string
	next   int
	stats  map[string]gitops.CommitStats
	err    error
}

const lineStatsBatchSize = 50

func (o Options) disablesGraph() bool {
	return o.CleanView || o.PlainView
}

func (o Options) showsLineDiffs() bool {
	return !o.HideLineDiffs
}

func NewModel(repo *gitops.Repository) Model {
	return NewModelWithOptions(repo, Options{})
}

func NewModelWithOptions(repo *gitops.Repository, options Options) Model {
	options.GraphOrder = normalizedGraphOrder(options.GraphOrder)
	headRef, _ := repo.GetHead()
	currentBranch := ""
	if headRef != nil && headRef.Name().IsBranch() {
		currentBranch = headRef.Name().Short()
	}

	var commits []gitops.CommitInfo
	var graph *gitops.Graph
	var err error
	if currentBranch != "" {
		if options.disablesGraph() {
			commits, err = repo.ListCommitsFromRefWithStats("refs/heads/"+currentBranch, false)
		} else {
			commits, graph, err = repo.ListCommitsFromRefWithGraphOrderAndStats("refs/heads/"+currentBranch, options.GraphOrder, false)
		}
	} else if options.disablesGraph() {
		commits, err = repo.ListAllCommitsWithStats(false)
	} else {
		commits, graph, err = repo.ListAllCommitsWithGraphOrderAndStats(options.GraphOrder, false)
	}
	if graph == nil {
		graph = &gitops.Graph{}
	}
	if err != nil {
		return Model{
			err:             err,
			commits:         []gitops.CommitInfo{},
			graph:           &gitops.Graph{},
			options:         options,
			editQueue:       make([]gitops.ForgeChange, 0),
			editMap:         make(map[string]*gitops.ForgeChange),
			selectedCommits: make(map[string]bool),
			help:            help.New(),
			keys:            defaultKeyMap(),
		}
	}

	delegate := commitDelegate{}
	l := list.New(commitListItems(commits), delegate, 80, 20)
	l.Title = "git-backtrack"
	l.SetShowStatusBar(true)
	l.SetFilteringEnabled(false)
	l.Styles.Title = titleStyle

	branches, _ := repo.ListBranches()
	branchItems := make([]list.Item, len(branches))
	for i, b := range branches {
		branchItems[i] = branchItem{name: b}
	}
	bd := branchDelegate{}
	bl := list.New(branchItems, bd, 80, 20)
	bl.Title = "Switch Branch"
	bl.SetShowStatusBar(false)
	bl.SetFilteringEnabled(false)
	bl.Styles.Title = titleStyle

	return Model{
		state:           ViewList,
		repo:            repo,
		commits:         commits,
		authorHistory:   commits,
		graph:           graph,
		editQueue:       make([]gitops.ForgeChange, 0),
		editMap:         make(map[string]*gitops.ForgeChange),
		selectedCommits: make(map[string]bool),
		help:            help.New(),
		keys:            defaultKeyMap(),
		options:         options,
		list:            l,
		currentBranch:   currentBranch,
		branchList:      bl,
	}
}

func loadAuthorHistory(repo *gitops.Repository, currentBranch string, fallback []gitops.CommitInfo) []gitops.CommitInfo {
	if currentBranch == "" {
		return fallback
	}
	commits, err := repo.ListAllCommitsWithStats(false)
	if err != nil {
		return fallback
	}
	return commits
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(loadAuthorHistoryCmd(m.repo, m.currentBranch, m.authorHistory), loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex()))
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetSize(msg.Width, m.height-2)
		m.branchList.SetSize(msg.Width, m.height-2)
		return m, nil

	case authorHistoryLoadedMsg:
		if msg.branch == m.currentBranch {
			m.authorHistory = msg.commits
		}
		return m, nil

	case lineStatsBatchLoadedMsg:
		if msg.branch != m.currentBranch || !m.options.showsLineDiffs() {
			return m, nil
		}
		if msg.err != nil {
			m.revertStatus = fmt.Sprintf("Line diff stats failed: %v", msg.err)
			return m, nil
		}
		m.applyLineStats(msg.stats)
		return m, loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex())

	case tea.KeyMsg:
		switch m.state {
		case ViewList:
			return m.handleListKey(msg)
		case ViewEdit:
			return m.handleEditKey(msg)
		case ViewBatchEdit:
			return m.handleBatchEditKey(msg)
		case ViewConfirm:
			return m.handleConfirmKey(msg)
		case ViewResult:
			return m.handleResultKey(msg)
		case ViewBranch:
			return m.handleBranchKey(msg)
		case ViewSettings:
			return m.handleSettingsKey(msg)
		case ViewAuthSettings:
			return m.handleAuthSettingsKey(msg)
		case ViewBackupRestore:
			return m.handleBackupRestoreKey(msg)
		}
	}

	var cmd tea.Cmd
	switch m.state {
	case ViewBranch:
		m.branchList, cmd = m.branchList.Update(msg)
	default:
		m.list, cmd = m.list.Update(msg)
	}
	return m, cmd
}

func loadAuthorHistoryCmd(repo *gitops.Repository, currentBranch string, fallback []gitops.CommitInfo) tea.Cmd {
	if currentBranch == "" {
		return nil
	}
	return func() tea.Msg {
		return authorHistoryLoadedMsg{branch: currentBranch, commits: loadAuthorHistory(repo, currentBranch, fallback)}
	}
}

func loadLineStatsBatchCmd(repo *gitops.Repository, currentBranch string, commits []gitops.CommitInfo, start int) tea.Cmd {
	if start < 0 || start >= len(commits) {
		return nil
	}
	end := start + lineStatsBatchSize
	if end > len(commits) {
		end = len(commits)
	}
	hashes := make([]plumbing.Hash, 0, end-start)
	for _, commit := range commits[start:end] {
		if commit.StatsLoaded {
			continue
		}
		hashes = append(hashes, commit.Hash)
	}
	if len(hashes) == 0 {
		return loadLineStatsBatchCmd(repo, currentBranch, commits, end)
	}
	return func() tea.Msg {
		stats, err := repo.LoadCommitStats(hashes)
		byHash := make(map[string]gitops.CommitStats, len(stats))
		for hash, stat := range stats {
			byHash[hash.String()] = stat
		}
		return lineStatsBatchLoadedMsg{branch: currentBranch, next: end, stats: byHash, err: err}
	}
}

func (m Model) handleListKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit):
		return m, tea.Quit

	case key.Matches(msg, m.keys.PageUp):
		m.moveListPage(-1)
		return m, nil

	case key.Matches(msg, m.keys.PageDown):
		m.moveListPage(1)
		return m, nil

	case key.Matches(msg, m.keys.Parent):
		m.jumpToParent()
		return m, nil

	case key.Matches(msg, m.keys.Edit):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.editingCommit = &m.commits[idx]
			m.initEditFields()
			m.editErr = ""
			m.state = ViewEdit
		}
		return m, nil

	case key.Matches(msg, m.keys.Select):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			hash := m.commits[idx].Hash.String()
			m.selectedCommits[hash] = !m.selectedCommits[hash]
		}
		return m, nil

	case key.Matches(msg, m.keys.Undo):
		m.undoLastChange()
		return m, nil

	case key.Matches(msg, m.keys.Drop):
		if len(m.commits) == 0 {
			return m, nil
		}
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) > 0 {
			m.applyWithUndo(func() {
				m.toggleDropForCommits(selectedCommits)
			})
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.applyWithUndo(func() {
				m.toggleDropForCommits([]gitops.CommitInfo{m.commits[idx]})
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Combine):
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) < 2 {
			return m, nil
		}
		idx := m.list.Index()
		if idx < 0 || idx >= len(m.commits) || !m.selectedCommits[m.commits[idx].Hash.String()] {
			return m, nil
		}
		m.applyWithUndo(func() {
			m.toggleCombineForCommits(selectedCommits, m.commits[idx].Hash)
		})
		return m, nil

	case key.Matches(msg, m.keys.BatchEdit):
		selectedCount := 0
		for _, v := range m.selectedCommits {
			if v {
				selectedCount++
			}
		}
		if selectedCount == 0 {
			return m, nil
		}
		m.initBatchFields()
		m.state = ViewBatchEdit
		return m, nil

	case key.Matches(msg, m.keys.TimingFix):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx < 0 || idx >= len(m.commits) || !hasTimeAnomaly(m.commits[idx], m.commits, m.editMap) {
			return m, nil
		}
		selected := descendantSelection(m.commits, m.commits[idx].Hash.String())
		adjustment := minimumTimingFixAdjustment(m.commits, selected, m.editMap)
		adjustmentText := formatPositiveTimeAdjustment(adjustment)
		if adjustmentText == "" {
			return m, nil
		}
		m.selectedCommits = selected
		m.initBatchFields()
		m.batchFields[m.batchFocus].Blur()
		m.batchFocus = 2
		m.batchFields[m.batchFocus].SetValue(adjustmentText)
		m.batchFields[m.batchFocus].Focus()
		m.state = ViewBatchEdit
		return m, nil

	case key.Matches(msg, m.keys.Reset):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			hash := m.commits[idx].Hash.String()
			m.applyWithUndo(func() {
				m.dissolveFolds([]string{hash})
				m.removeChange(hash)
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Shorten):
		if len(m.commits) == 0 {
			return m, nil
		}
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) > 0 {
			m.applyWithUndo(func() {
				m.shortenMessageForCommits(selectedCommits)
			})
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.applyWithUndo(func() {
				m.shortenMessageForCommits([]gitops.CommitInfo{m.commits[idx]})
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Refresh):
		return m, m.refresh()

	case key.Matches(msg, m.keys.Apply):
		if len(m.editQueue) == 0 {
			return m, nil
		}
		// Replay everything up front so conflicts and refused changes show
		// on the confirm screen instead of after confirming.
		m.plan, m.planErr = gitops.NewHistoryRewriter(m.repo).Plan(m.editQueue)
		m.state = ViewConfirm
		return m, nil

	case key.Matches(msg, m.keys.SwitchBranch):
		m.state = ViewBranch
		return m, nil

	case key.Matches(msg, m.keys.Settings):
		m.state = ViewSettings
		return m, nil

	case msg.String() == "R":
		return m.openBackupRestore()
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	m.updateListScrollOffset(m.visibleListRows())
	return m, cmd
}

func (m *Model) moveListPage(direction int) {
	if len(m.commits) == 0 || direction == 0 {
		return
	}
	maxRows := m.visibleListRows()
	selectedIndex := m.list.Index()
	targetIndex := pageMoveTargetIndex(len(m.commits), selectedIndex, maxRows, direction)
	if !m.options.disablesGraph() && m.graph != nil {
		targetIndex = pageMoveTargetCommit(m.graph, len(m.commits), selectedIndex, maxRows, direction)
	}
	m.list.Select(targetIndex)
	m.updateListScrollOffset(maxRows)
}

func (m *Model) jumpToParent() {
	idx := m.list.Index()
	if idx < 0 || idx >= len(m.commits) {
		return
	}
	for _, parent := range m.commits[idx].Parents {
		for parentIndex, commit := range m.commits {
			if commit.Hash == parent {
				m.list.Select(parentIndex)
				m.updateListScrollOffset(m.visibleListRows())
				return
			}
		}
	}
}

func (m *Model) updateListScrollOffset(maxRows int) {
	selectedIndex := m.list.Index()
	if m.options.disablesGraph() {
		m.scrollOffset = scrollOffsetForSelectedIndex(len(m.commits), selectedIndex, m.scrollOffset, maxRows)
		return
	}
	if m.graph == nil {
		return
	}
	m.scrollOffset = scrollOffsetForSelectedCommit(m.graph, selectedIndex, m.scrollOffset, maxRows)
}

func (m Model) visibleListRows() int {
	maxRows := m.height - 2
	if maxRows <= 0 {
		maxRows = 20
	}
	return maxRows
}

func (m *Model) initEditFields() {
	m.editFields = make([]textinput.Model, int(Message))

	commit := m.editingCommit
	existingChange := m.editMap[commit.Hash.String()]

	name := commit.AuthorName
	email := commit.AuthorEmail
	date := commit.AuthorDate.In(time.Local).Format("2006-01-02")
	timeStr := commit.AuthorDate.In(time.Local).Format("15:04:05")
	msg := commit.Message
	committerDate := ""

	if existingChange != nil {
		if existingChange.NewAuthor != nil {
			name = existingChange.NewAuthor.Name
			email = existingChange.NewAuthor.Email
		}
		if existingChange.NewDate != nil {
			date = existingChange.NewDate.In(time.Local).Format("2006-01-02")
			timeStr = existingChange.NewDate.In(time.Local).Format("15:04:05")
		}
		if existingChange.NewMessage != "" {
			msg = existingChange.NewMessage
		}
		if existingChange.NewCommitterDate != nil {
			committerDate = existingChange.NewCommitterDate.In(time.Local).Format("2006-01-02 15:04:05")
		}
	}
	msg = displayCommitMessage(msg)

	m.editFields[FieldName] = textinput.New()
	m.editFields[FieldName].Placeholder = "Author name"
	m.editFields[FieldName].SetValue(name)
	m.editFields[FieldName].Width = 40
	m.editFields[FieldName].Focus()

	m.editFields[Email] = textinput.New()
	m.editFields[Email].Placeholder = "email@example.com"
	m.editFields[Email].SetValue(email)
	m.editFields[Email].Width = 40

	m.editFields[Date] = textinput.New()
	m.editFields[Date].Placeholder = "YYYY-MM-DD"
	m.editFields[Date].SetValue(date)
	m.editFields[Date].Width = 40

	m.editFields[Time] = textinput.New()
	m.editFields[Time].Placeholder = "HH:MM:SS"
	m.editFields[Time].SetValue(timeStr)
	m.editFields[Time].Width = 40

	m.editFields[CommitterDate] = textinput.New()
	m.editFields[CommitterDate].Placeholder = "automatic"
	m.editFields[CommitterDate].SetValue(committerDate)
	m.editFields[CommitterDate].Width = 40

	m.messageField = textarea.New()
	m.messageField.Placeholder = "Commit message"
	m.messageField.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter"), key.WithHelp("shift+enter", "newline"))
	m.messageField.SetValue(msg)
	m.messageField.SetWidth(60)
	m.messageField.SetHeight(messageHeight(msg))

	m.focusField = FieldName
	m.completeIdx = noCompletionIndex
}

func messageHeight(msg string) int {
	if msg == "" {
		return 3
	}
	lines := strings.Count(msg, "\n") + 1
	height := lines + 2
	if height < 3 {
		height = 3
	}
	if height > 10 {
		height = 10
	}
	return height
}

func displayCommitMessage(message string) string {
	message = stripTerminalControls(message)
	lines := strings.Split(message, "\n")
	for i, line := range lines {
		normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(line), " ", ""))
		if strings.HasPrefix(normalized, "#conflicts") || strings.HasPrefix(normalized, "#conflics") {
			return strings.TrimRight(strings.Join(lines[:i], "\n"), "\n")
		}
	}
	return message
}

func stripTerminalControls(value string) string {
	var b strings.Builder
	skippingEscape := false
	skippingCSI := false
	for _, r := range value {
		if skippingCSI {
			if r >= 0x40 && r <= 0x7e {
				skippingCSI = false
			}
			continue
		}
		if skippingEscape {
			if r == '[' {
				skippingCSI = true
			}
			skippingEscape = false
			continue
		}
		if r == 0x1b {
			skippingEscape = true
			continue
		}
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m *Model) initBatchFields() {
	m.batchFields = make([]textinput.Model, 6)

	m.batchFields[0] = textinput.New()
	m.batchFields[0].Placeholder = "Author name (empty = keep original)"
	m.batchFields[0].SetValue("")
	m.batchFields[0].Width = 40
	m.batchFields[0].Focus()

	m.batchFields[1] = textinput.New()
	m.batchFields[1].Placeholder = "Author email (empty = keep original)"
	m.batchFields[1].SetValue("")
	m.batchFields[1].Width = 40

	m.batchFields[2] = textinput.New()
	m.batchFields[2].Placeholder = "Time adjust: -2h, +1d, -30m (empty = keep)"
	m.batchFields[2].SetValue("")
	m.batchFields[2].Width = 40

	m.batchFields[3] = textinput.New()
	m.batchFields[3].Placeholder = "Message (empty = keep original)"
	m.batchFields[3].SetValue("")
	m.batchFields[3].Width = 60

	m.batchFields[4] = textinput.New()
	m.batchFields[4].Placeholder = "Time spread: +1h, -30m (weighted distribution)"
	m.batchFields[4].SetValue("")
	m.batchFields[4].Width = 40

	m.batchFields[5] = textinput.New()
	m.batchFields[5].Placeholder = "Smart adjust: +10h (weighted by commit size/type)"
	m.batchFields[5].SetValue("")
	m.batchFields[5].Width = 40

	m.batchFocus = 0
	m.completeIdx = noCompletionIndex
}

func (m Model) handleEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd

	switch {
	case key.Matches(msg, m.keys.Cancel):
		m.state = ViewList
		m.editingCommit = nil
		return m, nil

	case key.Matches(msg, m.keys.Confirm):
		if _, ok := editCompletionKind(m.focusField); ok {
			if m.acceptEditCompletion(true) {
				return m, nil
			}
		}
		change, err := m.buildForgeChange()
		if err != nil {
			m.editErr = err.Error()
			return m, nil
		}
		m.editErr = ""
		before := cloneForgeChanges(m.editQueue)
		hashStr := change.OriginalHash.String()
		// The edit replaces whatever was queued for this commit; a fold must
		// not keep a member that no longer folds.
		m.dissolveFolds([]string{hashStr})

		if change.HasChanges() {
			if m.editMap == nil {
				m.editMap = make(map[string]*gitops.ForgeChange)
			}
			if m.editMap[hashStr] != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						changeCopy := change
						m.editQueue[i] = changeCopy
						m.editMap[hashStr] = &m.editQueue[i]
						break
					}
				}
			} else {
				changeCopy := change
				m.editQueue = append(m.editQueue, changeCopy)
				m.editMap[hashStr] = &m.editQueue[len(m.editQueue)-1]
			}
		} else if m.editMap != nil && m.editMap[hashStr] != nil {
			delete(m.editMap, hashStr)
			newQueue := make([]gitops.ForgeChange, 0, len(m.editQueue))
			for _, c := range m.editQueue {
				if c.OriginalHash.String() != hashStr {
					newQueue = append(newQueue, c)
				}
			}
			m.editQueue = newQueue
			// Rebuild editMap pointers since slice backing array may have changed
			for i := range m.editQueue {
				m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
			}
		}
		m.recordUndoIfChanged(before)
		m.state = ViewList
		m.editingCommit = nil
		return m, nil

	case key.Matches(msg, m.keys.Tab),
		key.Matches(msg, m.keys.ShiftEnter) && m.focusField != Message:
		if m.focusField == Message {
			m.messageField.Blur()
		} else {
			m.editFields[m.focusField].Blur()
		}
		m.focusField = (m.focusField + 1) % editFieldCount
		m.completeIdx = noCompletionIndex
		if m.focusField == Message {
			m.messageField.Focus()
		} else {
			m.editFields[m.focusField].Focus()
		}
		return m, nil

	case key.Matches(msg, m.keys.ShiftTab):
		if m.focusField == Message {
			m.messageField.Blur()
		} else {
			m.editFields[m.focusField].Blur()
		}
		m.focusField = (m.focusField + editFieldCount - 1) % editFieldCount
		m.completeIdx = noCompletionIndex
		if m.focusField == Message {
			m.messageField.Focus()
		} else {
			m.editFields[m.focusField].Focus()
		}
		return m, nil

	case key.Matches(msg, m.keys.CompleteNext):
		if m.moveEditCompletion(1) {
			return m, nil
		}

	case key.Matches(msg, m.keys.CompletePrev):
		if m.moveEditCompletion(-1) {
			return m, nil
		}

	case key.Matches(msg, m.keys.CompletePick):
		if m.acceptEditCompletion(false) {
			return m, nil
		}
	}

	if m.focusField == Message {
		m.messageField, cmd = m.messageField.Update(msg)
	} else {
		before := m.editFields[m.focusField].Value()
		m.editFields[m.focusField], cmd = m.editFields[m.focusField].Update(msg)
		if m.editFields[m.focusField].Value() != before {
			m.completeIdx = noCompletionIndex
		}
	}
	return m, cmd
}

func (m Model) editCompletionCandidates() ([]string, bool) {
	kind, ok := editCompletionKind(m.focusField)
	if !ok || int(m.focusField) >= len(m.editFields) {
		return nil, false
	}
	candidates := authorCompletionCandidates(m.completionCommits(), kind, m.editFields[m.focusField].Value(), maxAuthorCompletions)
	return candidates, len(candidates) > 0
}

func (m *Model) moveEditCompletion(direction int) bool {
	candidates, ok := m.editCompletionCandidates()
	if !ok {
		return false
	}
	if m.completeIdx == noCompletionIndex {
		if direction > 0 {
			m.completeIdx = 0
		} else {
			m.completeIdx = len(candidates) - 1
		}
	} else {
		m.completeIdx = normalizedCompletionIndex(m.completeIdx+direction, candidates)
	}
	return true
}

func (m *Model) acceptEditCompletion(requireSelected bool) bool {
	candidates, ok := m.editCompletionCandidates()
	if !ok {
		return false
	}
	idx := m.completeIdx
	if idx < 0 {
		if requireSelected {
			return false
		}
		idx = 0
	}
	m.editFields[m.focusField].SetValue(candidates[normalizedCompletionIndex(idx, candidates)])
	m.completeIdx = noCompletionIndex
	return true
}

func (m Model) handleBranchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Cancel):
		m.state = ViewList
		return m, nil

	case key.Matches(msg, m.keys.Confirm):
		idx := m.branchList.Index()
		if idx >= 0 && idx < len(m.branchList.Items()) {
			item := m.branchList.Items()[idx]
			if bi, ok := item.(branchItem); ok {
				err := m.repo.SwitchBranch(bi.name)
				if err != nil {
					m.err = err
					m.state = ViewList
					return m, nil
				}
				m.currentBranch = bi.name
				m.editQueue = make([]gitops.ForgeChange, 0)
				m.editMap = make(map[string]*gitops.ForgeChange)
				m.undoStack = nil
				m.selectedCommits = make(map[string]bool)
				cmd := m.refresh()
				m.state = ViewList
				return m, cmd
			}
		}
		m.state = ViewList
		return m, nil
	}

	var cmd tea.Cmd
	m.branchList, cmd = m.branchList.Update(msg)
	return m, cmd
}

func (m Model) handleSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Settings):
		m.state = ViewList
		return m, nil

	case key.Matches(msg, m.keys.Up):
		m.settingsIndex = (m.settingsIndex + int(settingCount) - 1) % int(settingCount)
		return m, nil

	case key.Matches(msg, m.keys.Down):
		m.settingsIndex = (m.settingsIndex + 1) % int(settingCount)
		return m, nil

	case key.Matches(msg, m.keys.Confirm), key.Matches(msg, m.keys.Select):
		if SettingItem(m.settingsIndex) == SettingAuthKeys {
			m.initAuthFields()
			m.state = ViewAuthSettings
			return m, nil
		}
		cmd := m.toggleSetting(SettingItem(m.settingsIndex))
		m.updateListScrollOffset(m.visibleListRows())
		return m, cmd
	}
	return m, nil
}

func (m *Model) toggleSetting(item SettingItem) tea.Cmd {
	switch item {
	case SettingOverviewMode:
		m.cycleOverviewMode()
	case SettingGraphOrder:
		m.cycleGraphOrder()
	case SettingTimezone:
		m.options.ShowTimezone = !m.options.ShowTimezone
	case SettingEmail:
		m.options.ShowEmail = !m.options.ShowEmail
	case SettingLineDiffs:
		m.options.HideLineDiffs = !m.options.HideLineDiffs
		return loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex())
	case SettingAllowUnsigned:
		m.options.AllowUnsigned = !m.options.AllowUnsigned
	}
	return nil
}

func (m *Model) initAuthFields() {
	m.authFields = make([]textinput.Model, 5)
	email := m.defaultAuthEmail()
	m.authEmails = m.authEmailCandidates(email)
	if !containsString(m.authEmails, strings.ToLower(strings.TrimSpace(email))) && len(m.authEmails) > 0 {
		email = m.authEmails[0]
	}
	m.authEmail = indexOfString(m.authEmails, strings.ToLower(strings.TrimSpace(email)))
	cfg := &gitops.MailAuthConfig{Email: email}
	if email != "" {
		if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
			cfg = existing
		}
	}
	placeholders := []string{"email@example.com", "GitHub token", "GitLab token", "GPG private key path", "SSH private key path"}
	values := []string{cfg.Email, cfg.GitHubToken, cfg.GitLabToken, cfg.GPGPrivateKeyPath, cfg.SSHPrivateKeyPath}
	for i := range m.authFields {
		m.authFields[i] = textinput.New()
		m.authFields[i].Placeholder = placeholders[i]
		m.authFields[i].SetValue(values[i])
		m.authFields[i].Width = 60
	}
	m.authFields[0].Focus()
	m.authFocus = 0
}

func (m *Model) loadAuthEmail(email string) {
	email = strings.TrimSpace(email)
	if len(m.authFields) < 5 {
		return
	}
	cfg := &gitops.MailAuthConfig{Email: email}
	if email != "" {
		if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
			cfg = existing
		}
	}
	values := []string{cfg.Email, cfg.GitHubToken, cfg.GitLabToken, cfg.GPGPrivateKeyPath, cfg.SSHPrivateKeyPath}
	for i, value := range values {
		m.authFields[i].SetValue(value)
	}
}

func (m Model) authEmailCandidates(current string) []string {
	emails := make([]string, 0)
	add := func(email string) {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" || containsString(emails, email) {
			return
		}
		emails = append(emails, email)
	}
	for _, commit := range m.commits {
		add(commit.AuthorEmail)
	}
	emails = append(emails, "")
	return emails
}

func containsString(values []string, value string) bool {
	return indexOfString(values, value) >= 0
}

func indexOfString(values []string, value string) int {
	for i, item := range values {
		if item == value {
			return i
		}
	}
	return -1
}

func (m Model) defaultAuthEmail() string {
	if len(m.commits) > 0 {
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) && strings.TrimSpace(m.commits[idx].AuthorEmail) != "" {
			return strings.TrimSpace(m.commits[idx].AuthorEmail)
		}
	}
	if id, err := m.repo.GetUserIdentity(); err == nil && id != nil {
		return strings.TrimSpace(id.Email)
	}
	return ""
}

func (m Model) handleAuthSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	save := func() {
		if len(m.authFields) >= 5 {
			email := m.authFields[0].Value()
			if strings.TrimSpace(email) == "" {
				return
			}
			cfg := gitops.MailAuthConfig{Email: email}
			if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
				cfg = *existing
			}
			cfg.Email = email
			cfg.GitHubToken = m.authFields[1].Value()
			cfg.GitLabToken = m.authFields[2].Value()
			// A key field left as it was keeps the configured key, including
			// one imported or picked from the keyring with `auth set`, which
			// the field cannot show; only an edited or cleared path changes it.
			gpgPath := strings.TrimSpace(m.authFields[3].Value())
			switch {
			case gpgPath == strings.TrimSpace(cfg.GPGPrivateKeyPath):
			case gpgPath != "":
				privateKey, fingerprint, keyID, err := gitops.ReadGPGPrivateKey(gpgPath)
				if err != nil {
					m.err = err
					return
				}
				cfg.GPGPrivateKey = privateKey
				cfg.GPGFingerprint = fingerprint
				cfg.GPGKeyID = keyID
				cfg.GPGKey = ""
				cfg.GPGPrivateKeyPath = gpgPath
			default:
				cfg.GPGPrivateKey = ""
				cfg.GPGFingerprint = ""
				cfg.GPGKeyID = ""
				cfg.GPGPrivateKeyPath = ""
			}
			sshPath := strings.TrimSpace(m.authFields[4].Value())
			switch {
			case sshPath == strings.TrimSpace(cfg.SSHPrivateKeyPath):
			case sshPath != "":
				key, err := gitops.ReadSSHKey(sshPath)
				if err != nil {
					m.err = err
					return
				}
				cfg.SSHPrivateKey = key
				cfg.SSHPrivateKeyPath = sshPath
			default:
				cfg.SSHPrivateKey = ""
				cfg.SSHPrivateKeyPath = ""
			}
			err := m.repo.SetMailAuthConfig(cfg, true)
			if err != nil {
				m.err = err
			}
		}
	}
	saveAndReturn := func() (tea.Model, tea.Cmd) {
		save()
		m.state = ViewSettings
		return m, nil
	}
	switchEmail := func(direction int) (tea.Model, tea.Cmd) {
		save()
		m.authEmails = m.authEmailCandidates(m.authFields[0].Value())
		if len(m.authEmails) == 0 {
			return m, nil
		}
		current := strings.ToLower(strings.TrimSpace(m.authFields[0].Value()))
		idx := indexOfString(m.authEmails, current)
		if idx < 0 {
			idx = m.authEmail
		}
		m.authEmail = (idx + direction + len(m.authEmails)) % len(m.authEmails)
		m.loadAuthEmail(m.authEmails[m.authEmail])
		return m, nil
	}
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Confirm):
		return saveAndReturn()
	case key.Matches(msg, m.keys.Tab), key.Matches(msg, m.keys.CompleteNext):
		return switchEmail(1)
	case key.Matches(msg, m.keys.ShiftTab), key.Matches(msg, m.keys.CompletePrev):
		return switchEmail(-1)
	case key.Matches(msg, m.keys.Down):
		m.authFields[m.authFocus].Blur()
		m.authFocus = (m.authFocus + 1) % len(m.authFields)
		m.authFields[m.authFocus].Focus()
		return m, nil
	case key.Matches(msg, m.keys.Up):
		m.authFields[m.authFocus].Blur()
		m.authFocus = (m.authFocus + len(m.authFields) - 1) % len(m.authFields)
		m.authFields[m.authFocus].Focus()
		return m, nil
	}
	m.authFields[m.authFocus], cmd = m.authFields[m.authFocus].Update(msg)
	return m, cmd
}

func normalizedGraphOrder(order gitops.GraphOrder) gitops.GraphOrder {
	normalized, err := gitops.ParseGraphOrder(string(order))
	if err != nil {
		return gitops.DefaultGraphOrder()
	}
	return normalized
}

func (m *Model) cycleOverviewMode() {
	switch {
	case !m.options.disablesGraph():
		m.options.PlainView = true
	case m.options.PlainView:
		m.options.PlainView = false
		m.options.CleanView = true
	default:
		m.options.CleanView = false
		if err := m.ensureGraphLoaded(); err != nil {
			m.err = err
		}
	}
}

func (m *Model) cycleGraphOrder() {
	m.options.GraphOrder = m.options.GraphOrder.Next()
	m.graph = &gitops.Graph{}
	if !m.options.disablesGraph() {
		if err := m.ensureGraphLoaded(); err != nil {
			m.err = err
		}
	}
}

func (m *Model) ensureGraphLoaded() error {
	if m.graph != nil && len(m.graph.Rows) > 0 {
		return nil
	}

	var commits []gitops.CommitInfo
	var graph *gitops.Graph
	var err error
	if m.currentBranch != "" {
		commits, graph, err = m.repo.ListCommitsFromRefWithGraphOrderAndStats("refs/heads/"+m.currentBranch, m.options.GraphOrder, false)
	} else {
		commits, graph, err = m.repo.ListAllCommitsWithGraphOrderAndStats(m.options.GraphOrder, false)
	}
	if err != nil {
		return err
	}
	if graph == nil {
		graph = &gitops.Graph{}
	}
	preserveLineStats(commits, m.commits)
	m.commits = commits
	m.authorHistory = commits
	m.graph = graph
	m.list.SetItems(commitListItems(commits))
	return nil
}

func (m Model) handleBatchEditKey(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, m.keys.Cancel):
			m.state = ViewList
			return m, nil

		case key.Matches(msg, m.keys.Confirm):
			if _, ok := batchCompletionKind(m.batchFocus); ok {
				if m.acceptBatchCompletion(true) {
					return m, nil
				}
			}
			return m.applyBatchChanges()

		case key.Matches(msg, m.keys.Tab), key.Matches(msg, m.keys.ShiftEnter):
			m.batchFields[m.batchFocus].Blur()
			m.batchFocus = (m.batchFocus + 1) % len(m.batchFields)
			m.completeIdx = noCompletionIndex
			m.batchFields[m.batchFocus].Focus()
			return m, nil

		case key.Matches(msg, m.keys.ShiftTab):
			m.batchFields[m.batchFocus].Blur()
			m.batchFocus = (m.batchFocus + len(m.batchFields) - 1) % len(m.batchFields)
			m.completeIdx = noCompletionIndex
			m.batchFields[m.batchFocus].Focus()
			return m, nil

		case key.Matches(msg, m.keys.CompleteNext):
			if m.moveBatchCompletion(1) {
				return m, nil
			}

		case key.Matches(msg, m.keys.CompletePrev):
			if m.moveBatchCompletion(-1) {
				return m, nil
			}

		case key.Matches(msg, m.keys.CompletePick):
			if m.acceptBatchCompletion(false) {
				return m, nil
			}
		}
	}

	var cmd tea.Cmd
	before := m.batchFields[m.batchFocus].Value()
	m.batchFields[m.batchFocus], cmd = m.batchFields[m.batchFocus].Update(msg)
	if m.batchFields[m.batchFocus].Value() != before {
		m.completeIdx = noCompletionIndex
	}
	return m, cmd
}

func (m Model) batchCompletionCandidates() ([]string, bool) {
	kind, ok := batchCompletionKind(m.batchFocus)
	if !ok || m.batchFocus >= len(m.batchFields) {
		return nil, false
	}
	candidates := authorCompletionCandidates(m.completionCommits(), kind, m.batchFields[m.batchFocus].Value(), maxAuthorCompletions)
	return candidates, len(candidates) > 0
}

func (m Model) completionCommits() []gitops.CommitInfo {
	if len(m.authorHistory) > 0 {
		return m.authorHistory
	}
	return m.commits
}

func (m *Model) moveBatchCompletion(direction int) bool {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return false
	}
	if m.completeIdx == noCompletionIndex {
		if direction > 0 {
			m.completeIdx = 0
		} else {
			m.completeIdx = len(candidates) - 1
		}
	} else {
		m.completeIdx = normalizedCompletionIndex(m.completeIdx+direction, candidates)
	}
	return true
}

func (m *Model) acceptBatchCompletion(requireSelected bool) bool {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return false
	}
	idx := m.completeIdx
	if idx < 0 {
		if requireSelected {
			return false
		}
		idx = 0
	}
	m.batchFields[m.batchFocus].SetValue(candidates[normalizedCompletionIndex(idx, candidates)])
	m.completeIdx = noCompletionIndex
	return true
}

func (m Model) applyBatchChanges() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.batchFields[0].Value())
	email := strings.TrimSpace(m.batchFields[1].Value())
	timeAdjust := strings.TrimSpace(m.batchFields[2].Value())
	newMessage := strings.TrimSpace(m.batchFields[3].Value())
	timeSpread := strings.TrimSpace(m.batchFields[4].Value())
	smartAdjust := strings.TrimSpace(m.batchFields[5].Value())
	before := cloneForgeChanges(m.editQueue)

	if m.editMap == nil {
		m.editMap = make(map[string]*gitops.ForgeChange)
	}

	// Parse time spread duration if provided
	var timeSpreadDuration time.Duration
	var hasTimeSpread bool
	if timeSpread != "" {
		if d, ok := parseDuration(timeSpread); ok {
			timeSpreadDuration = d
			hasTimeSpread = true
		}
	}

	var smartAdjustDuration time.Duration
	var hasSmartAdjust bool
	if smartAdjust != "" {
		if d, ok := parseDuration(smartAdjust); ok {
			smartAdjustDuration = d
			hasSmartAdjust = true
		}
	}

	for hashStr, selected := range m.selectedCommits {
		if !selected {
			continue
		}

		var commit *gitops.CommitInfo
		for i := range m.commits {
			if m.commits[i].Hash.String() == hashStr {
				commit = &m.commits[i]
				break
			}
		}
		if commit == nil {
			continue
		}

		// Start with existing change if any, otherwise create new
		var change gitops.ForgeChange
		existingChange := m.editMap[hashStr]
		if existingChange != nil && (existingChange.Operation == gitops.ForgeDrop || existingChange.Operation == gitops.ForgeCombine) {
			continue
		}
		if existingChange != nil {
			change = *existingChange // Copy existing changes
		} else {
			change = gitops.ForgeChange{
				OriginalHash: commit.Hash,
			}
		}

		// Merge author changes: preserve existing values if new ones are empty
		if name != "" || email != "" {
			newAuthor := &gitops.AuthorInfo{
				Name:  name,
				Email: email,
			}
			// Preserve existing modified values if batch input is empty
			if existingChange != nil && existingChange.NewAuthor != nil {
				if name == "" {
					newAuthor.Name = existingChange.NewAuthor.Name
				}
				if email == "" {
					newAuthor.Email = existingChange.NewAuthor.Email
				}
			} else {
				// Use original commit values if batch input is empty
				if name == "" {
					newAuthor.Name = commit.AuthorName
				}
				if email == "" {
					newAuthor.Email = commit.AuthorEmail
				}
			}
			change.NewAuthor = newAuthor
		}

		// Merge time adjustment: accumulate on top of existing modified date
		if timeAdjust != "" {
			// Start from existing modified date if present, otherwise from original
			baseDate := commit.AuthorDate
			if existingChange != nil && existingChange.NewDate != nil {
				baseDate = *existingChange.NewDate
			}
			adjustedDate, err := adjustTime(baseDate, timeAdjust)
			if err == nil {
				change.NewDate = &adjustedDate
			}
		}

		// Merge message: use provided message, otherwise preserve existing
		if newMessage != "" {
			change.NewMessage = newMessage
		} else if existingChange != nil && existingChange.NewMessage != "" {
			// Preserve existing message change
			change.NewMessage = existingChange.NewMessage
		}

		if change.HasChanges() {
			if m.editMap[hashStr] != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						changeCopy := change
						m.editQueue[i] = changeCopy
						break
					}
				}
			} else {
				changeCopy := change
				m.editQueue = append(m.editQueue, changeCopy)
			}
		} else if m.editMap != nil && m.editMap[hashStr] != nil {
			newQueue := make([]gitops.ForgeChange, 0, len(m.editQueue))
			for _, c := range m.editQueue {
				if c.OriginalHash.String() != hashStr {
					newQueue = append(newQueue, c)
				}
			}
			m.editQueue = newQueue
		}
	}

	// Rebuild editMap pointers since slice modifications may have invalidated them
	m.editMap = make(map[string]*gitops.ForgeChange)
	for i := range m.editQueue {
		m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
	}

	if hasSmartAdjust {
		// Smart adjust weighs commits by size; line stats load lazily (and
		// not at all while line diffs are hidden), so fetch what is missing.
		m.loadSelectedLineStats()
		smartAdjustMap := calculateSmartTimeAdjust(m.commits, m.selectedCommits, smartAdjustDuration)
		for hashStr, smartDuration := range smartAdjustMap {
			if smartDuration == 0 {
				continue
			}
			existingChange := m.editMap[hashStr]
			if existingChange != nil && existingChange.Operation != gitops.ForgeEdit {
				continue
			}
			var change gitops.ForgeChange
			if existingChange != nil {
				change = *existingChange
			} else {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						change = gitops.ForgeChange{OriginalHash: m.commits[i].Hash}
						break
					}
				}
			}

			baseDate := change.NewDate
			if baseDate == nil {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						baseDate = &m.commits[i].AuthorDate
						break
					}
				}
			}
			if baseDate != nil {
				newDate := baseDate.Add(smartDuration)
				change.NewDate = &newDate
			}

			if existingChange != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						m.editQueue[i] = change
						break
					}
				}
			} else {
				m.editQueue = append(m.editQueue, change)
			}
		}

		m.editMap = make(map[string]*gitops.ForgeChange)
		for i := range m.editQueue {
			m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
		}
	}

	if hasTimeSpread {
		timeSpreadMap := calculateTimeSpread(m.commits, m.selectedCommits, timeSpreadDuration, m.editMap)
		for hashStr, spreadDuration := range timeSpreadMap {
			if spreadDuration == 0 {
				continue
			}
			existingChange := m.editMap[hashStr]
			if existingChange != nil && existingChange.Operation != gitops.ForgeEdit {
				continue
			}
			var change gitops.ForgeChange
			if existingChange != nil {
				change = *existingChange
			} else {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						change = gitops.ForgeChange{
							OriginalHash: m.commits[i].Hash,
						}
						break
					}
				}
			}

			baseDate := change.NewDate
			if baseDate == nil {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						baseDate = &m.commits[i].AuthorDate
						break
					}
				}
			}
			if baseDate != nil {
				newDate := baseDate.Add(spreadDuration)
				change.NewDate = &newDate
			}

			if existingChange != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						m.editQueue[i] = change
						break
					}
				}
			} else {
				m.editQueue = append(m.editQueue, change)
			}
		}

		m.editMap = make(map[string]*gitops.ForgeChange)
		for i := range m.editQueue {
			m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
		}
	}

	m.recordUndoIfChanged(before)
	m.selectedCommits = make(map[string]bool)
	m.state = ViewList
	return m, nil
}

// parseCommitterDate reads the edit screen's committer date: empty leaves it
// to the engine (kept, or following a changed author date by 60-150s).
func parseCommitterDate(value string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return &parsed, nil
		}
	}
	return nil, fmt.Errorf("invalid committer date %q: use YYYY-MM-DD HH:MM:SS or leave it empty", value)
}

// buildForgeChange turns the edit screen into a change, refusing input that
// would otherwise be dropped or written as a broken commit.
func (m Model) buildForgeChange() (gitops.ForgeChange, error) {
	change := gitops.ForgeChange{
		OriginalHash: m.editingCommit.Hash,
	}

	name := strings.TrimSpace(m.editFields[FieldName].Value())
	email := strings.TrimSpace(m.editFields[Email].Value())
	if name != m.editingCommit.AuthorName || email != m.editingCommit.AuthorEmail {
		author := gitops.AuthorInfo{Name: name, Email: email}
		if err := author.Validate(); err != nil {
			return change, err
		}
		change.NewAuthor = &author
	}

	newDateTime, err := parseDateTime(m.editFields[Date].Value(), m.editFields[Time].Value(), time.Local)
	if err != nil {
		return change, fmt.Errorf("invalid date or time: %w", err)
	}
	if !newDateTime.Equal(m.editingCommit.AuthorDate) {
		change.NewDate = &newDateTime
	}
	committerDate, err := parseCommitterDate(m.editFields[CommitterDate].Value())
	if err != nil {
		return change, err
	}
	change.NewCommitterDate = committerDate

	if m.messageField.Value() != displayCommitMessage(m.editingCommit.Message) {
		change.NewMessage = m.messageField.Value()
	}

	return change, nil
}

func (m Model) handleConfirmKey(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, m.keys.Cancel):
			m.state = ViewList
			return m, nil

		case key.Matches(msg, m.keys.Confirm):
			if m.planErr != nil || m.plan == nil {
				return m, nil
			}
			// Apply creates the backup itself, right before refs move.
			rewriter := gitops.NewHistoryRewriter(m.repo)
			rewriter.AllowUnsigned = m.options.AllowUnsigned
			result, err := rewriter.Apply(m.plan)
			m.plan = nil
			if err != nil {
				m.err = err
			} else {
				m.result = result
				m.pushAccounts, _ = m.repo.ListPushAccounts()
				m.pushIndex = 0
				m.pushStatus = ""
				m.revertStatus = ""
				cmd := m.refresh()
				m.state = ViewResult
				return m, cmd
			}
			m.state = ViewResult
			return m, nil
		}
	}
	return m, nil
}

func (m Model) handleResultKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit):
		return m, tea.Quit
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Up):
		m.pushIndex = (m.pushIndex + len(m.pushAccounts) - 1) % len(m.pushAccounts)
		m.pushStatus = ""
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Down):
		m.pushIndex = (m.pushIndex + 1) % len(m.pushAccounts)
		m.pushStatus = ""
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Confirm):
		account := m.pushAccounts[m.pushIndex]
		if err := m.repo.PushWithAccount(account); err != nil {
			m.pushStatus = fmt.Sprintf("Push failed: %v", err)
		} else {
			m.pushStatus = fmt.Sprintf("Pushed with %s %s", account.Email, account.Forge)
		}
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && msg.String() == "F":
		account := m.pushAccounts[m.pushIndex]
		if err := m.repo.ForcePushWithAccount(account); err != nil {
			m.pushStatus = fmt.Sprintf("Force push failed: %v", err)
		} else {
			m.pushStatus = fmt.Sprintf("Force pushed with %s %s", account.Email, account.Forge)
		}
		return m, nil
	case m.err == nil && msg.String() == "R":
		return m.openBackupRestore()
	case key.Matches(msg, m.keys.Confirm):
		return m, tea.Quit
	}
	return m, nil
}

func (m Model) openBackupRestore() (tea.Model, tea.Cmd) {
	rewriter := gitops.NewHistoryRewriter(m.repo)
	backups, err := rewriter.ListBackups()
	if err != nil {
		m.revertStatus = fmt.Sprintf("Failed to list backups: %v", err)
		return m, nil
	}
	if len(backups) == 0 {
		m.revertStatus = "No backups found"
		return m, nil
	}
	m.backups = backups
	m.backupIndex = len(backups) - 1
	m.restorePlan = nil
	m.state = ViewBackupRestore
	return m, nil
}

func (m Model) handleBackupRestoreKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.restorePlan != nil {
		return m.handleRestoreConfirmKey(msg)
	}
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit):
		m.state = ViewList
		return m, nil
	case key.Matches(msg, m.keys.Up):
		m.backupIndex = (m.backupIndex + len(m.backups) - 1) % len(m.backups)
		return m, nil
	case key.Matches(msg, m.keys.Down):
		m.backupIndex = (m.backupIndex + 1) % len(m.backups)
		return m, nil
	case key.Matches(msg, m.keys.Confirm):
		if len(m.backups) == 0 {
			m.state = ViewList
			return m, nil
		}
		plan, err := gitops.NewHistoryRewriter(m.repo).PlanRestore(m.backups[m.backupIndex], false)
		if err != nil {
			m.revertStatus = fmt.Sprintf("Restore failed: %v", err)
			m.state = ViewList
			return m, nil
		}
		m.restorePlan = plan
		return m, nil
	}
	return m, nil
}

// handleRestoreConfirmKey applies the restore shown on the confirm screen, or
// goes back to the backup list.
func (m Model) handleRestoreConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit):
		m.restorePlan = nil
		return m, nil
	case key.Matches(msg, m.keys.Confirm):
		plan := m.restorePlan
		m.restorePlan = nil
		m.state = ViewList
		if len(plan.Moves) == 0 {
			m.revertStatus = "Nothing to restore from " + plan.Backup
			return m, nil
		}
		result, err := gitops.NewHistoryRewriter(m.repo).Restore(plan)
		if err != nil {
			m.revertStatus = fmt.Sprintf("Restore failed: %v", err)
			return m, nil
		}
		m.revertStatus = fmt.Sprintf("Restored %s (undo with backup %s)", plan.Backup, strings.TrimPrefix(result.UndoBackup, "refs/backtrack-backup/"))
		return m, m.refresh()
	}
	return m, nil
}

func (m *Model) refresh() tea.Cmd {
	var commits []gitops.CommitInfo
	var graph *gitops.Graph
	var err error
	if m.currentBranch != "" {
		if m.options.disablesGraph() {
			commits, err = m.repo.ListCommitsFromRefWithStats("refs/heads/"+m.currentBranch, false)
		} else {
			commits, graph, err = m.repo.ListCommitsFromRefWithGraphOrderAndStats("refs/heads/"+m.currentBranch, m.options.GraphOrder, false)
		}
	} else if m.options.disablesGraph() {
		commits, err = m.repo.ListAllCommitsWithStats(false)
	} else {
		commits, graph, err = m.repo.ListAllCommitsWithGraphOrderAndStats(m.options.GraphOrder, false)
	}
	if err != nil {
		return nil
	}
	if graph == nil {
		graph = &gitops.Graph{}
	}
	preserveLineStats(commits, m.commits)
	m.commits = commits
	m.authorHistory = commits
	m.graph = graph
	m.editQueue = make([]gitops.ForgeChange, 0)
	m.editMap = make(map[string]*gitops.ForgeChange)
	m.undoStack = nil
	m.list.SetItems(commitListItems(commits))
	return tea.Batch(loadAuthorHistoryCmd(m.repo, m.currentBranch, commits), loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex()))
}

func (m Model) lineDiffsLoaded() bool {
	for _, commit := range m.commits {
		if !commit.StatsLoaded {
			return false
		}
	}
	return true
}

func (m Model) firstUnloadedLineDiffIndex() int {
	if !m.options.showsLineDiffs() {
		return -1
	}
	for i, commit := range m.commits {
		if !commit.StatsLoaded {
			return i
		}
	}
	return -1
}

func (m *Model) loadSelectedLineStats() {
	var missing []plumbing.Hash
	for _, commit := range m.commits {
		if m.selectedCommits[commit.Hash.String()] && !commit.StatsLoaded {
			missing = append(missing, commit.Hash)
		}
	}
	if len(missing) == 0 || m.repo == nil {
		return
	}
	stats, err := m.repo.LoadCommitStats(missing)
	if err != nil {
		m.revertStatus = fmt.Sprintf("Line diff stats failed: %v", err)
		return
	}
	byHash := make(map[string]gitops.CommitStats, len(stats))
	for hash, stat := range stats {
		byHash[hash.String()] = stat
	}
	m.applyLineStats(byHash)
}

func (m *Model) applyLineStats(stats map[string]gitops.CommitStats) {
	if len(stats) == 0 {
		return
	}
	for i := range m.commits {
		stat, ok := stats[m.commits[i].Hash.String()]
		if !ok {
			continue
		}
		m.commits[i].Additions = stat.Additions
		m.commits[i].Deletions = stat.Deletions
		m.commits[i].StatsLoaded = true
	}
	m.list.SetItems(commitListItems(m.commits))
}

func preserveLineStats(commits []gitops.CommitInfo, loaded []gitops.CommitInfo) {
	if len(commits) == 0 || len(loaded) == 0 {
		return
	}
	statsByHash := make(map[string]gitops.CommitStats, len(loaded))
	for _, commit := range loaded {
		if !commit.StatsLoaded {
			continue
		}
		statsByHash[commit.Hash.String()] = gitops.CommitStats{Additions: commit.Additions, Deletions: commit.Deletions}
	}
	for i := range commits {
		stat, ok := statsByHash[commits[i].Hash.String()]
		if !ok {
			continue
		}
		commits[i].Additions = stat.Additions
		commits[i].Deletions = stat.Deletions
		commits[i].StatsLoaded = true
	}
}

func commitListItems(commits []gitops.CommitInfo) []list.Item {
	items := make([]list.Item, len(commits))
	for i, commit := range commits {
		items[i] = commitItem{commit: commit}
	}
	return items
}

func (m Model) View() string {
	if m.err != nil {
		return errorStyle.Render(fmt.Sprintf("Error: %v", m.err))
	}

	switch m.state {
	case ViewList:
		return m.renderListView()
	case ViewEdit:
		return m.renderEditView()
	case ViewBatchEdit:
		return m.renderBatchEditView()
	case ViewConfirm:
		return m.renderConfirmView()
	case ViewResult:
		return m.renderResultView()
	case ViewBranch:
		return m.renderBranchView()
	case ViewSettings:
		return m.renderSettingsView()
	case ViewAuthSettings:
		return m.renderAuthSettingsView()
	case ViewBackupRestore:
		return m.renderBackupRestoreView()
	default:
		return ""
	}
}

func (m Model) renderListView() string {
	var b strings.Builder
	if m.err != nil {
		return errorStyle.Render(fmt.Sprintf("Error: %v", m.err))
	}
	if len(m.commits) == 0 {
		return statusStyle.Render("No commits found in repository")
	}
	if !m.options.disablesGraph() && (m.graph == nil || len(m.graph.Rows) == 0) {
		return statusStyle.Render("Loading...")
	}
	selectedCount := 0
	for _, v := range m.selectedCommits {
		if v {
			selectedCount++
		}
	}

	var headerParts []string
	headerParts = append(headerParts, "git-backtrack")
	if m.currentBranch != "" {
		headerParts = append(headerParts, m.currentBranch)
	}
	headerParts = append(headerParts, fmt.Sprintf("%d commits", len(m.commits)))
	if selectedCount > 0 {
		headerParts = append(headerParts, fmt.Sprintf("%d selected", selectedCount))
	}
	if len(m.editQueue) > 0 {
		headerParts = append(headerParts, fmt.Sprintf("%d pending", len(m.editQueue)))
	}

	b.WriteString(titleStyle.Render(strings.Join(headerParts, " | ")))
	b.WriteString("\n")
	if m.revertStatus != "" {
		b.WriteString(statusStyle.Render(m.revertStatus))
		b.WriteString("\n")
	}
	maxRows := m.height - 2
	if maxRows <= 0 {
		maxRows = 20
	}
	if m.options.CleanView {
		m.renderCleanRows(&b, maxRows, selectedCount)
		return b.String()
	}
	if m.options.PlainView {
		m.renderPlainRows(&b, maxRows, selectedCount)
		return b.String()
	}

	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	style := gitops.DefaultGraphStyle()
	folds := m.foldDisplayIndex()
	authorWidth := m.authorColumnWidth(folds)
	statWidth := gitops.StatColumnWidth(m.commits)

	visualLinesRendered := 0
	rowIndex := m.scrollOffset
	for rowIndex < len(m.graph.Rows) && visualLinesRendered < maxRows {
		row := m.graph.Rows[rowIndex]
		lineWidth := m.width - 6

		if !row.IsCommit || row.CommitIndex < 0 || row.CommitIndex >= len(m.commits) {
			line := gitops.RenderGraphLineWithColumnWidths(m.graph, m.commits, rowIndex, lineWidth, style, false, "", 0, authorWidth, statWidth)
			b.WriteString("      ")
			b.WriteString(line)
			b.WriteString("\n")
			visualLinesRendered++
			rowIndex++
			continue
		}

		commitIndex := row.CommitIndex
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		showLineDiffs := m.options.showsLineDiffs()

		line := gitops.RenderGraphLineWithColumnWidthsAndOptions(m.graph, m.commits, rowIndex, lineWidth, style, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
		if change != nil {
			prefixText := truncateForWidth(row.Prefix, lineWidth)
			prefix := gitops.RenderGraphPrefix(prefixText, style, highlight)
			commitWidth := lineWidth - len(prefixText)
			if commitWidth < 0 {
				commitWidth = 0
			}
			if change.Operation == gitops.ForgeDrop {
				line = prefix + renderDroppedCommit(commit, commitWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			} else if change.Operation == gitops.ForgeCombine {
				fold := folds.ByHash[commit.Hash.String()]
				line = prefix + renderCombinedCommit(commit, fold, commitWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			} else {
				line = prefix + renderModifiedCommit(commit, change, commitWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			}
		}

		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else {
			if highlight {
				selMarker = bgStyle.Render("    ")
			} else {
				selMarker = "    "
			}
		}

		var fullLine string
		if highlight {
			fullLine = bgStyle.Render("> ") + selMarker + line
		} else {
			fullLine = "  " + selMarker + line
		}

		b.WriteString(fullLine)
		b.WriteString("\n")
		visualLinesRendered++
		rowIndex++
	}

	b.WriteString(m.renderListFooter(selectedCount))
	return b.String()
}

func (m Model) renderCleanRows(b *strings.Builder, maxRows int, selectedCount int) {
	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	folds := m.foldDisplayIndex()

	start := scrollOffsetForSelectedIndex(len(m.commits), m.list.Index(), m.scrollOffset, maxRows)
	if start < 0 {
		start = 0
	}
	lineWidth := m.width - 6
	if lineWidth <= 0 {
		lineWidth = 80
	}

	visualLinesRendered := 0
	for commitIndex := start; commitIndex < len(m.commits) && visualLinesRendered < maxRows; commitIndex++ {
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		line := renderCleanCommit(commit, change, folds.ByHash[commit.Hash.String()], lineWidth, highlight, suffix, suffixWidth, m.options.ShowTimezone, m.options.ShowEmail, m.options.showsLineDiffs())
		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else if highlight {
			selMarker = bgStyle.Render("    ")
		} else {
			selMarker = "    "
		}

		if highlight {
			b.WriteString(bgStyle.Render("> "))
		} else {
			b.WriteString("  ")
		}
		b.WriteString(selMarker)
		b.WriteString(line)
		b.WriteString("\n")
		visualLinesRendered++
	}

	b.WriteString(m.renderListFooter(selectedCount))
}

func (m Model) renderPlainRows(b *strings.Builder, maxRows int, selectedCount int) {
	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	folds := m.foldDisplayIndex()
	authorWidth := m.authorColumnWidth(folds)
	statWidth := gitops.StatColumnWidth(m.commits)

	start := scrollOffsetForSelectedIndex(len(m.commits), m.list.Index(), m.scrollOffset, maxRows)
	if start < 0 {
		start = 0
	}
	lineWidth := m.width - 6
	if lineWidth <= 0 {
		lineWidth = 80
	}

	visualLinesRendered := 0
	for commitIndex := start; commitIndex < len(m.commits) && visualLinesRendered < maxRows; commitIndex++ {
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		showLineDiffs := m.options.showsLineDiffs()
		line := gitops.RenderCommitLineWithColumnWidthsAndOptions(commit, lineWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
		if change != nil {
			if change.Operation == gitops.ForgeDrop {
				line = renderDroppedCommit(commit, lineWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			} else if change.Operation == gitops.ForgeCombine {
				line = renderCombinedCommit(commit, folds.ByHash[commit.Hash.String()], lineWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			} else {
				line = renderModifiedCommit(commit, change, lineWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
			}
		}

		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else if highlight {
			selMarker = bgStyle.Render("    ")
		} else {
			selMarker = "    "
		}

		if highlight {
			b.WriteString(bgStyle.Render("> "))
		} else {
			b.WriteString("  ")
		}
		b.WriteString(selMarker)
		b.WriteString(line)
		b.WriteString("\n")
		visualLinesRendered++
	}

	b.WriteString(m.renderListFooter(selectedCount))
}

type footerAction struct {
	key   string
	label string
}

func (m Model) renderListFooter(selectedCount int) string {
	actions := []footerAction{}
	if selectedCount > 0 {
		actions = append(actions,
			footerAction{key: "d", label: "drop"},
			footerAction{key: "f", label: "fold"},
			footerAction{key: "space", label: "select"},
			footerAction{key: "b", label: "batch"},
		)
	} else {
		actions = append(actions,
			footerAction{key: "e", label: "edit"},
			footerAction{key: "p", label: "parent"},
			footerAction{key: "d", label: "drop"},
			footerAction{key: "space", label: "select"},
			footerAction{key: "b", label: "batch"},
		)
	}
	if idx := m.list.Index(); idx >= 0 && idx < len(m.commits) && hasTimeAnomaly(m.commits[idx], m.commits, m.editMap) {
		actions = append(actions, footerAction{key: "T", label: "fix time"})
	}
	actions = append(actions, footerAction{key: "X", label: "shorten"})
	if idx := m.list.Index(); idx >= 0 && idx < len(m.commits) && m.editMap[m.commits[idx].Hash.String()] != nil {
		actions = append(actions, footerAction{key: "c", label: "clear"})
	}
	if len(m.undoStack) > 0 {
		actions = append(actions, footerAction{key: "u", label: "undo"})
	}
	actions = append(actions,
		footerAction{key: "B", label: "switch"},
		footerAction{key: "s", label: "settings"},
		footerAction{key: "r", label: "refresh"},
		footerAction{key: "R", label: "restore"},
		footerAction{key: "a", label: "apply"},
		footerAction{key: "q", label: "quit"},
	)
	return renderFooter(actions, m.width)
}

func renderFooter(actions []footerAction, width int) string {
	if len(actions) == 0 {
		return ""
	}
	parts := make([]string, 0, len(actions))
	for _, action := range actions {
		part := footerKeyStyle.Render(action.key)
		if action.label != "" {
			part += " " + footerTextStyle.Render(action.label)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, footerTextStyle.Render("  "))
}

func (m Model) renderBatchEditView() string {
	var b strings.Builder
	selectedCount := 0
	for _, v := range m.selectedCommits {
		if v {
			selectedCount++
		}
	}

	b.WriteString(titleStyle.Render(fmt.Sprintf("Batch Edit: %d commits", selectedCount)))
	b.WriteString("\n\n")

	labels := []string{
		"Author Name",
		"Author Email",
		"Time Adjust",
		"Message",
		"Time Spread",
		"Smart Adjust",
	}
	placeholders := []string{
		"(empty = keep original)",
		"(empty = keep original)",
		"e.g., -2h, +1d, -30m",
		"(empty = keep original)",
		"e.g., +1h, -30m (weighted)",
		"e.g., +10h (size/type weighted)",
	}

	for i, input := range m.batchFields {
		prefix := "  "
		if i == m.batchFocus {
			prefix = "> "
		}
		b.WriteString(prefix + labelStyle.Render(labels[i]+": "))
		b.WriteString(input.View())
		b.WriteString(" " + statusStyle.Render(placeholders[i]))
		b.WriteString("\n")
		if i == m.batchFocus {
			if line := m.renderBatchCompletionLine(); line != "" {
				b.WriteString(line)
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("\n")
	actions := []footerAction{{key: "tab", label: "next"}}
	if _, ok := batchCompletionKind(m.batchFocus); ok {
		actions = append(actions, footerAction{key: "←/→", label: "complete"})
		if m.completeIdx >= 0 {
			actions = append(actions, footerAction{key: "enter", label: "accept"})
		} else {
			actions = append(actions, footerAction{key: "enter", label: "apply"})
		}
	} else {
		actions = append(actions, footerAction{key: "enter", label: "apply"})
	}
	actions = append(actions,
		footerAction{key: "shift+enter", label: "next"},
		footerAction{key: "esc", label: "cancel"},
	)
	b.WriteString(renderFooter(actions, m.width))

	return b.String()
}

func (m Model) renderEditView() string {
	if m.editingCommit == nil {
		return ""
	}

	var b strings.Builder

	b.WriteString(titleStyle.Render(fmt.Sprintf("Edit Commit: %s", m.editingCommit.ShortHash)))
	b.WriteString("\n\n")

	labels := []string{"Author Name", "Author Email", "Date (YYYY-MM-DD)", "Time (HH:MM:SS)", "Committer date (YYYY-MM-DD HH:MM:SS, empty = automatic)"}
	for i, input := range m.editFields {
		prefix := "  "
		if i == int(m.focusField) {
			prefix = "> "
		}
		b.WriteString(prefix + labelStyle.Render(labels[i]+": "))
		if i == int(m.focusField) {
			b.WriteString(editStyle.Render(input.View()))
		} else {
			b.WriteString(statusStyle.Render(input.View()))
		}
		b.WriteString("\n")
		if i == int(m.focusField) {
			if line := m.renderEditCompletionLine(); line != "" {
				b.WriteString(line)
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	prefix := "  "
	if m.focusField == Message {
		prefix = "> "
	}
	b.WriteString(prefix + labelStyle.Render("Message:"))
	b.WriteString("\n")
	if m.focusField == Message {
		b.WriteString(editStyle.Render(m.messageField.View()))
	} else {
		b.WriteString(statusStyle.Render(m.messageField.View()))
	}
	b.WriteString("\n\n")

	b.WriteString(statusStyle.Render("Original: "))
	b.WriteString(fmt.Sprintf("%s <%s> %s",
		m.editingCommit.AuthorName,
		m.editingCommit.AuthorEmail,
		formatCommitTime(m.editingCommit.AuthorDate, m.options.ShowTimezone)))
	b.WriteString("\n")
	b.WriteString(statusStyle.Render("Original Message:"))
	b.WriteString("\n")
	b.WriteString(displayCommitMessage(m.editingCommit.Message))
	b.WriteString("\n\n")
	if m.editErr != "" {
		b.WriteString(errorStyle.Render("Cannot save: " + m.editErr))
		b.WriteString("\n\n")
	}

	actions := []footerAction{{key: "tab", label: "next"}}
	if _, ok := editCompletionKind(m.focusField); ok {
		actions = append(actions, footerAction{key: "←/→", label: "complete"})
		if m.completeIdx >= 0 {
			actions = append(actions, footerAction{key: "enter", label: "accept"})
		} else {
			actions = append(actions, footerAction{key: "enter", label: "save"})
		}
	} else {
		actions = append(actions, footerAction{key: "enter", label: "save"})
		if m.focusField == Message {
			actions = append(actions, footerAction{key: "shift+enter", label: "newline"})
		}
	}
	if m.focusField != Message {
		actions = append(actions, footerAction{key: "shift+enter", label: "next"})
	}
	actions = append(actions, footerAction{key: "esc", label: "cancel"})
	b.WriteString(renderFooter(actions, m.width))

	return b.String()
}

func (m Model) renderEditCompletionLine() string {
	candidates, ok := m.editCompletionCandidates()
	if !ok {
		return ""
	}
	return renderCompletionLine(candidates, m.completeIdx)
}

func (m Model) renderBatchCompletionLine() string {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return ""
	}
	return renderCompletionLine(candidates, m.completeIdx)
}

func renderCompletionLine(candidates []string, selected int) string {
	if len(candidates) == 0 {
		return ""
	}
	parts := make([]string, 0, len(candidates))
	for i, candidate := range candidates {
		text := " " + candidate + " "
		if selected != noCompletionIndex && i == normalizedCompletionIndex(selected, candidates) {
			parts = append(parts, completeHitStyle.Render(text))
		} else {
			parts = append(parts, completeStyle.Render(text))
		}
	}
	return "    " + completeStyle.Render("complete ") + strings.Join(parts, completeStyle.Render(" "))
}

func (m Model) renderConfirmView() string {
	var b strings.Builder
	folds := m.foldDisplayIndex()
	renderedFolds := make(map[int]bool)
	itemIndex := 1

	b.WriteString(titleStyle.Render("Confirm Changes"))
	b.WriteString("\n\n")
	b.WriteString(fmt.Sprintf("About to rewrite %d commits:\n\n", len(m.editQueue)))

	for _, change := range m.editQueue {
		if change.Operation == gitops.ForgeCombine {
			fold := folds.ByHash[change.OriginalHash.String()]
			if renderedFolds[fold.ID] {
				continue
			}
			renderedFolds[fold.ID] = true
			b.WriteString(fmt.Sprintf("  %d. Fold %d: %s\n", itemIndex, fold.ID, shortHashList(fold.Hashes)))
			b.WriteString(fmt.Sprintf("     Operation: fold %d commits into one\n", len(fold.Hashes)))
			b.WriteString("\n")
			itemIndex++
			continue
		}

		b.WriteString(fmt.Sprintf("  %d. %s\n", itemIndex, change.OriginalHash.String()[:7]))
		if change.Operation == gitops.ForgeDrop {
			b.WriteString("     Operation: drop commit\n")
			b.WriteString("\n")
			itemIndex++
			continue
		}
		if change.NewAuthor != nil {
			b.WriteString(fmt.Sprintf("     Author: %s <%s>\n", change.NewAuthor.Name, change.NewAuthor.Email))
		}
		if change.NewDate != nil {
			b.WriteString(fmt.Sprintf("     Date: %s\n", formatCommitTime(*change.NewDate, m.options.ShowTimezone)))
		}
		if change.NewMessage != "" {
			fullMsg := strings.ReplaceAll(change.NewMessage, "\n", " ")
			b.WriteString(fmt.Sprintf("     Message: %s\n", fullMsg))
		}
		b.WriteString("\n")
		itemIndex++
	}

	if m.planErr != nil {
		b.WriteString(errorStyle.Render("These changes cannot be applied:"))
		b.WriteString("\n")
		for _, line := range planErrorLines(m.planErr) {
			b.WriteString("  " + line + "\n")
		}
		b.WriteString("\n")
		b.WriteString(renderFooter([]footerAction{{key: "esc", label: "back"}}, m.width))
		return b.String()
	}
	if m.plan != nil {
		b.WriteString(fmt.Sprintf("%d commits get new hashes (including replayed descendants).\n", m.plan.Rewritten()))
		for _, line := range planWarningLines(m.plan) {
			b.WriteString(statusStyle.Render("  ! "+line) + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString(errorStyle.Render("This will rewrite git history!"))
	b.WriteString("\n\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "confirm"},
		{key: "esc", label: "cancel"},
	}, m.width))

	return b.String()
}

func planErrorLines(err error) []string {
	var planErrs gitops.PlanErrors
	if errors.As(err, &planErrs) {
		lines := make([]string, len(planErrs))
		for i, planErr := range planErrs {
			lines[i] = planErr.Error()
		}
		return lines
	}
	return []string{err.Error()}
}

func planWarningLines(plan *gitops.RewritePlan) []string {
	var lines []string
	for hash, merged := range plan.DroppedMerges {
		lines = append(lines, fmt.Sprintf("dropping merge %s also removes the %d commit(s) it merged in", hash.String()[:7], merged))
	}
	for _, hash := range plan.EmptiedMerges {
		lines = append(lines, fmt.Sprintf("merge %s disappears: everything it merged in is dropped", hash.String()[:7]))
	}
	for tag := range plan.TagsOnRewritten {
		lines = append(lines, fmt.Sprintf("%s stays on the old history (tags never move)", strings.TrimPrefix(tag, "refs/tags/")))
	}
	for _, skipped := range plan.SkippedRefs {
		lines = append(lines, fmt.Sprintf("%s stays on the old history: %s", strings.TrimPrefix(skipped.Ref, "refs/heads/"), skipped.Reason))
	}
	sort.Strings(lines)
	return lines
}

func (m Model) renderResultView() string {
	var b strings.Builder

	if m.err != nil {
		b.WriteString(errorStyle.Render(fmt.Sprintf("Error: %v", m.err)))
		b.WriteString("\n\n")
		b.WriteString(statusStyle.Render("Press any key to exit"))
		return b.String()
	}

	b.WriteString(successStyle.Render("Changes applied successfully!"))
	b.WriteString("\n\n")

	if m.result != nil {
		b.WriteString(fmt.Sprintf("Rewrote %d commits\n", len(m.result.ChangedRefs)))
		if m.result.BackupRef != "" {
			b.WriteString(fmt.Sprintf("Backup: %s\n", m.result.BackupRef))
		}
		for _, skipped := range m.result.SkippedRefs {
			b.WriteString(fmt.Sprintf("Left on the old history: %s (%s)\n", skipped.Ref, skipped.Reason))
		}
		if len(m.result.Unsigned) > 0 {
			b.WriteString(fmt.Sprintf("Left unsigned (no signing key for their author): %s\n", shortHashList(m.result.Unsigned)))
		}
	}
	if len(m.pushAccounts) > 0 {
		b.WriteString("\nPush using:\n")
		for i, account := range m.pushAccounts {
			prefix := "  "
			if i == m.pushIndex {
				prefix = "> "
			}
			b.WriteString(fmt.Sprintf("%s%s (%s token)\n", prefix, account.Email, account.Forge))
		}
		if m.pushStatus != "" {
			b.WriteString("\n")
			b.WriteString(statusStyle.Render(m.pushStatus))
			b.WriteString("\n")
		}
	}
	if m.revertStatus != "" {
		b.WriteString("\n")
		b.WriteString(statusStyle.Render(m.revertStatus))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	if len(m.pushAccounts) > 0 {
		b.WriteString(renderFooter([]footerAction{
			{key: "↑/↓", label: "account"},
			{key: "enter", label: "push lease"},
			{key: "F", label: "force push"},
			{key: "R", label: "revert"},
			{key: "q", label: "exit"},
		}, m.width))
	} else {
		b.WriteString(renderFooter([]footerAction{
			{key: "R", label: "revert"},
			{key: "enter/q", label: "exit"},
		}, m.width))
	}

	return b.String()
}

func (m Model) renderBackupRestoreView() string {
	if m.restorePlan != nil {
		return m.renderRestoreConfirmView()
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("Restore Backup"))
	b.WriteString("\n\n")
	if len(m.backups) == 0 {
		b.WriteString(statusStyle.Render("No backups found"))
		b.WriteString("\n\n")
	} else {
		for i, backup := range m.backups {
			prefix := "  "
			if i == m.backupIndex {
				prefix = "> "
			}
			b.WriteString(prefix)
			b.WriteString(backup)
			if gitops.IsRestoreBackup(backup) {
				b.WriteString(statusStyle.Render("  (taken by a restore)"))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(renderFooter([]footerAction{
		{key: "↑/↓", label: "backup"},
		{key: "enter", label: "review"},
		{key: "esc/q", label: "cancel"},
	}, m.width))
	return b.String()
}

// renderRestoreConfirmView lists every branch the chosen restore moves or
// leaves alone before anything changes.
func (m Model) renderRestoreConfirmView() string {
	plan := m.restorePlan
	var b strings.Builder
	b.WriteString(titleStyle.Render("Restore " + strings.TrimPrefix(plan.Backup, "refs/backtrack-backup/")))
	b.WriteString("\n\n")
	if len(plan.Moves) == 0 {
		b.WriteString(statusStyle.Render("No branch would move."))
		b.WriteString("\n")
	}
	for _, move := range plan.Moves {
		from := "(deleted)"
		if !move.From.IsZero() {
			from = move.From.String()[:7]
		}
		fmt.Fprintf(&b, "  %s: %s -> %s\n", move.Ref.Short(), from, move.To.String()[:7])
	}
	for _, skipped := range plan.Skipped {
		b.WriteString(statusStyle.Render(fmt.Sprintf("  %s kept: %s", strings.TrimPrefix(skipped.Ref, "refs/heads/"), skipped.Reason)))
		b.WriteString("\n")
	}
	if len(plan.Moves) > 0 {
		b.WriteString("\n")
		b.WriteString(statusStyle.Render("The moved branches are saved as a new backup first, so this restore can be undone."))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "restore"},
		{key: "esc", label: "back"},
	}, m.width))
	return b.String()
}

func (m Model) renderBranchView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Switch Branch"))
	b.WriteString("\n\n")
	b.WriteString(m.branchList.View())
	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "select"},
		{key: "esc", label: "cancel"},
	}, m.width))
	return b.String()
}

func (m Model) renderSettingsView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Settings"))
	b.WriteString("\n\n")

	rows := []struct {
		label string
		value string
	}{
		{label: "Overview", value: m.overviewModeLabel()},
		{label: "Graph order", value: m.options.GraphOrder.Label()},
		{label: "Timezone offsets", value: settingEnabledLabel(m.options.ShowTimezone)},
		{label: "Author emails", value: settingEnabledLabel(m.options.ShowEmail)},
		{label: "Line diffs", value: settingEnabledLabel(m.options.showsLineDiffs())},
		{label: "Unsigned commits", value: allowUnsignedLabel(m.options.AllowUnsigned)},
		{label: "Auth keys", value: m.authKeysSummary()},
	}

	for i, row := range rows {
		prefix := "  "
		labelStyleToUse := labelStyle
		valueStyle := statusStyle
		if i == m.settingsIndex {
			prefix = "> "
			labelStyleToUse = labelStyle.Background(lipgloss.Color("237"))
			valueStyle = statusStyle.Background(lipgloss.Color("237"))
		}
		b.WriteString(prefix)
		b.WriteString(labelStyleToUse.Render(row.label))
		b.WriteString(": ")
		b.WriteString(valueStyle.Render(row.value))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter/space", label: "toggle"},
		{key: "s/esc/q", label: "close"},
	}, m.width))
	return b.String()
}

func allowUnsignedLabel(allow bool) string {
	if allow {
		return "allowed when an author has no signing key"
	}
	return "refused while commit.gpgsign is on"
}

func (m Model) authKeysSummary() string {
	email := m.defaultAuthEmail()
	if email == "" {
		return "global credentials"
	}
	cfg, err := m.repo.GetMailAuthConfig(email)
	if err != nil {
		return email
	}
	parts := []string{email}
	if cfg.GitHubToken != "" {
		parts = append(parts, "GitHub "+maskedSecret(cfg.GitHubToken))
	}
	if cfg.GitLabToken != "" {
		parts = append(parts, "GitLab "+maskedSecret(cfg.GitLabToken))
	}
	if cfg.GPGFingerprint != "" {
		parts = append(parts, "GPG "+cfg.GPGFingerprint)
	} else if cfg.GPGKey != "" {
		parts = append(parts, "GPG "+cfg.GPGKey)
	}
	if cfg.SSHPrivateKey != "" {
		parts = append(parts, "SSH set")
	}
	return strings.Join(parts, ", ")
}

func maskedSecret(value string) string {
	if value == "" {
		return "unset"
	}
	if len(value) <= 4 {
		return "****"
	}
	return "****" + value[len(value)-4:]
}

func (m Model) renderAuthSettingsView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Auth Keys"))
	b.WriteString("\n\n")
	labels := []string{"Email", "GitHub token", "GitLab token", "GPG private key path", "SSH private key path"}
	for i, field := range m.authFields {
		b.WriteString(labelStyle.Render(labels[i]))
		b.WriteString("\n")
		b.WriteString(field.View())
		b.WriteString("\n\n")
	}
	b.WriteString(statusStyle.Render("Saved to global git config for this email. Stored key material is not shown."))
	b.WriteString("\n\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "↑/↓", label: "field"},
		{key: "tab", label: "mail"},
		{key: "shift+tab", label: "prev mail"},
		{key: "enter/esc/q", label: "save"},
	}, m.width))
	return b.String()
}

func (m Model) overviewModeLabel() string {
	switch {
	case m.options.CleanView:
		return "clean"
	case m.options.PlainView:
		return "plain"
	default:
		return "graph"
	}
}

func settingEnabledLabel(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

func (m Model) authorColumnWidth(folds foldDisplayIndex) int {
	width := gitops.AuthorColumnWidthWithEmail(m.commits, m.options.ShowEmail)
	for _, commit := range m.commits {
		if change := m.editMap[commit.Hash.String()]; change != nil {
			name := gitops.FormatCommitAuthorIdentity(commit.AuthorName, commit.AuthorEmail, m.options.ShowEmail)
			if change.Operation == gitops.ForgeDrop {
				name = "[drop] " + name
			} else if change.Operation == gitops.ForgeCombine {
				name = folds.ByHash[commit.Hash.String()].Label + name
			} else if change.NewAuthor != nil {
				name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, m.options.ShowEmail || change.NewAuthor.Email != "")
			}
			if len(name) > width {
				width = len(name)
			}
		}
	}
	return width
}

func renderDroppedCommit(original gitops.CommitInfo, width int, highlight bool, suffix string, suffixWidth int, authorWidth int, statWidth int, showTimezone bool, showEmail bool, showLineDiffs bool) string {
	return renderTaggedCommit(original, "[drop] ", lipgloss.Color("9"), width, highlight, suffix, suffixWidth, authorWidth, statWidth, showTimezone, showEmail, showLineDiffs)
}

func renderCombinedCommit(original gitops.CommitInfo, fold foldDisplay, width int, highlight bool, suffix string, suffixWidth int, authorWidth int, statWidth int, showTimezone bool, showEmail bool, showLineDiffs bool) string {
	label := fold.Label
	color := fold.Color
	if label == "" {
		label = "[fold] "
	}
	if color == "" {
		color = "11"
	}
	return renderTaggedCommit(original, label, lipgloss.Color(color), width, highlight, suffix, suffixWidth, authorWidth, statWidth, showTimezone, showEmail, showLineDiffs)
}

func renderCommitSuffix(change *gitops.ForgeChange, hasTimeWarning bool, highlight bool, bg lipgloss.Color) (string, int) {
	parts := make([]string, 0, 3)
	width := 0
	if hasTimeWarning {
		text := " ⚠️time"
		style := errorStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewDate != nil {
		text := " [time]"
		style := editStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewMessage != "" {
		text := " [msg]"
		style := editStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	return strings.Join(parts, ""), width
}

func renderCleanCommit(original gitops.CommitInfo, change *gitops.ForgeChange, fold foldDisplay, width int, highlight bool, suffix string, suffixWidth int, showTimezone bool, showEmail bool, showLineDiffs bool) string {
	name := gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, showEmail)
	date := formatCommitTime(original.AuthorDate, showTimezone)
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]
	hashColor := lipgloss.Color("14")
	nameColor := lipgloss.Color("12")

	if change != nil {
		switch change.Operation {
		case gitops.ForgeDrop:
			name = "[drop] " + name
			hashColor = lipgloss.Color("9")
			nameColor = lipgloss.Color("9")
		case gitops.ForgeCombine:
			label := fold.Label
			color := fold.Color
			if label == "" {
				label = "[fold] "
			}
			if color == "" {
				color = "11"
			}
			name = label + name
			hashColor = lipgloss.Color(color)
			nameColor = lipgloss.Color(color)
		default:
			if change.NewAuthor != nil {
				name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, showEmail || change.NewAuthor.Email != "")
			}
			if change.NewDate != nil {
				date = formatCommitTime(*change.NewDate, showTimezone)
			}
			if change.NewMessage != "" {
				msg = strings.Split(change.NewMessage, "\n")[0]
				fullMsg = change.NewMessage
			}
		}
	}

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	bg := lipgloss.Color("237")
	hashStyle := lipgloss.NewStyle().Foreground(hashColor).Bold(true)
	nameStyle := lipgloss.NewStyle().Foreground(nameColor)
	dateStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	delStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	msgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("15"))
	sepStyle := lipgloss.NewStyle()

	if original.IsUnpushed {
		hashStyle = hashStyle.Bold(true)
		nameStyle = nameStyle.Bold(true)
		dateStyle = dateStyle.Bold(true)
		addStyle = addStyle.Bold(true)
		delStyle = delStyle.Bold(true)
		msgStyle = msgStyle.Bold(true)
	}

	if highlight {
		hashStyle = hashStyle.Background(bg)
		nameStyle = nameStyle.Background(bg)
		dateStyle = dateStyle.Background(bg)
		addStyle = addStyle.Background(bg)
		delStyle = delStyle.Background(bg)
		msgStyle = msgStyle.Background(bg)
		sepStyle = sepStyle.Background(bg)
	}

	addStr := gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), 0)
	delStr := gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), 0)
	staticWidth := len(original.ShortHash) + 1 + len(name) + 1 + len(date) + 1
	if showLineDiffs {
		statsWidth := len(addStr) + 1 + len(delStr)
		staticWidth += statsWidth + 1
	}
	msg = truncateForWidth(msg, width-staticWidth-suffixWidth-prefixWidth)

	sep := sepStyle.Render(" ")
	line := hashStyle.Render(original.ShortHash) + sep +
		nameStyle.Render(name) + sep +
		dateStyle.Render(date) + sep
	if showLineDiffs {
		line += addStyle.Render(addStr) + sep + delStyle.Render(delStr) + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += msgStyle.Render(msg)

	if highlight {
		line += suffix
		lineLen := staticWidth + prefixWidth + len(msg) + suffixWidth
		if width > lineLen {
			line += sepStyle.Render(strings.Repeat(" ", width-lineLen))
		}
	} else if suffix != "" {
		line += suffix
	}
	return line
}

func renderTaggedCommit(original gitops.CommitInfo, tag string, color lipgloss.Color, width int, highlight bool, suffix string, suffixWidth int, authorWidth int, statWidth int, showTimezone bool, showEmail bool, showLineDiffs bool) string {
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]
	date := formatCommitTime(original.AuthorDate, showTimezone)
	name := gitops.FormatCommitAuthor(tag+gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, showEmail), authorWidth)

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	bg := lipgloss.Color("237")
	hashStyle := lipgloss.NewStyle().Foreground(color).Bold(true)
	nameStyle := lipgloss.NewStyle().Foreground(color).Bold(true)
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	delStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	textStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sepStyle := lipgloss.NewStyle()

	if original.IsUnpushed {
		hashStyle = hashStyle.Bold(true)
		nameStyle = nameStyle.Bold(true)
		addStyle = addStyle.Bold(true)
		delStyle = delStyle.Bold(true)
		textStyle = textStyle.Bold(true)
	}

	if highlight {
		hashStyle = hashStyle.Background(bg)
		nameStyle = nameStyle.Background(bg)
		addStyle = addStyle.Background(bg)
		delStyle = delStyle.Background(bg)
		textStyle = textStyle.Background(bg)
		sepStyle = sepStyle.Background(bg)
	}

	addStr := gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), statWidth)
	delStr := gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), statWidth)
	staticWidth := len(original.ShortHash) + 2 + authorWidth + 2 + len(date) + 2
	if showLineDiffs {
		staticWidth += statWidth + 1 + statWidth + 2
	}
	availableForMsg := width - staticWidth - suffixWidth - prefixWidth
	msg = truncateForWidth(msg, availableForMsg)

	sep := sepStyle.Render("  ")
	statSep := sepStyle.Render(" ")
	line := hashStyle.Render(original.ShortHash) + sep + nameStyle.Render(name) + sep + textStyle.Render(date) + sep
	if showLineDiffs {
		line += addStyle.Render(addStr) + statSep + delStyle.Render(delStr) + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += textStyle.Render(msg)

	if highlight {
		line += suffix
		lineLen := staticWidth + prefixWidth + len(msg) + suffixWidth
		if width > lineLen {
			line += sepStyle.Render(strings.Repeat(" ", width-lineLen))
		}
	} else if suffix != "" {
		line += suffix
	}

	return line
}

func renderModifiedCommit(original gitops.CommitInfo, change *gitops.ForgeChange, width int, highlight bool, suffix string, suffixWidth int, authorWidth int, statWidth int, showTimezone bool, showEmail bool, showLineDiffs bool) string {
	name := gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, showEmail)
	date := formatCommitTime(original.AuthorDate, showTimezone)
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]

	if change.NewAuthor != nil {
		name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, showEmail || change.NewAuthor.Email != "")
	}
	if change.NewDate != nil {
		date = formatCommitTime(*change.NewDate, showTimezone)
	}
	if change.NewMessage != "" {
		msg = strings.Split(change.NewMessage, "\n")[0]
		fullMsg = change.NewMessage
	}

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	bg := lipgloss.Color("237")
	hashStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("14")).Bold(true)
	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	dateStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	delStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	msgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("15"))
	sepStyle := lipgloss.NewStyle()

	if original.IsUnpushed {
		hashStyle = hashStyle.Bold(true)
		nameStyle = nameStyle.Bold(true)
		dateStyle = dateStyle.Bold(true)
		addStyle = addStyle.Bold(true)
		delStyle = delStyle.Bold(true)
		msgStyle = msgStyle.Bold(true)
	}

	if highlight {
		hashStyle = hashStyle.Background(bg)
		nameStyle = nameStyle.Background(bg)
		dateStyle = dateStyle.Background(bg)
		addStyle = addStyle.Background(bg)
		delStyle = delStyle.Background(bg)
		msgStyle = msgStyle.Background(bg)
		sepStyle = sepStyle.Background(bg)
	}

	hashPart := hashStyle.Render(original.ShortHash)
	namePart := nameStyle.Render(gitops.FormatCommitAuthor(name, authorWidth))
	datePart := dateStyle.Render(date)
	addPart := addStyle.Render(gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), statWidth))
	delPart := delStyle.Render(gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), statWidth))

	staticWidth := len(original.ShortHash) + 2 + authorWidth + 2 + len(date) + 2
	if showLineDiffs {
		staticWidth += statWidth + 1 + statWidth + 2
	}
	availableForMsg := width - staticWidth - suffixWidth - prefixWidth
	msg = truncateForWidth(msg, availableForMsg)

	sep := sepStyle.Render("  ")
	statSep := sepStyle.Render(" ")
	line := hashPart + sep + namePart + sep + datePart + sep
	if showLineDiffs {
		line += addPart + statSep + delPart + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += msgStyle.Render(msg)

	if highlight {
		line += suffix
		lineLen := staticWidth + prefixWidth + len(msg) + suffixWidth
		if width > lineLen {
			line += sepStyle.Render(strings.Repeat(" ", width-lineLen))
		}
	} else if suffix != "" {
		line += suffix
	}

	return line
}

func truncateForWidth(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if len(value) <= width {
		return value
	}
	if width <= 3 {
		return value[:width]
	}
	return value[:width-3] + "..."
}

func multilineMessagePrefix(msg string) string {
	if !strings.Contains(msg, "\n") {
		return ""
	}
	lines := strings.Count(msg, "\n") + 1
	return fmt.Sprintf("[%d] ", lines)
}

type commitItem struct {
	commit gitops.CommitInfo
}

func (i commitItem) FilterValue() string {
	return i.commit.Message
}

type commitDelegate struct{}

func (d commitDelegate) Height() int                             { return 1 }
func (d commitDelegate) Spacing() int                            { return 0 }
func (d commitDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

func (d commitDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	i, ok := item.(commitItem)
	if !ok {
		return
	}

	line := fmt.Sprintf("%s  %s  %s  %s %s  %s",
		i.commit.ShortHash,
		i.commit.AuthorName,
		formatCommitTime(i.commit.AuthorDate, false),
		gitops.FormatCommitStatInfo("+", i.commit.Additions, i.commit.HasStats(), 0),
		gitops.FormatCommitStatInfo("-", i.commit.Deletions, i.commit.HasStats(), 0),
		strings.Split(i.commit.Message, "\n")[0],
	)

	if index%2 == 0 {
		line = lipgloss.NewStyle().Background(lipgloss.Color("235")).Render(line)
	}

	fmt.Fprintln(w, line)
}

type branchItem struct {
	name string
}

func (i branchItem) FilterValue() string { return i.name }

type branchDelegate struct{}

func (d branchDelegate) Height() int                             { return 1 }
func (d branchDelegate) Spacing() int                            { return 0 }
func (d branchDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

func (d branchDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	i, ok := item.(branchItem)
	if !ok {
		return
	}

	prefix := "  "
	if index == m.Index() {
		prefix = "> "
	}

	line := prefix + i.name
	if index == m.Index() {
		line = selectedStyle.Render(line)
	} else {
		line = statusStyle.Render(line)
	}

	fmt.Fprintln(w, line)
}
