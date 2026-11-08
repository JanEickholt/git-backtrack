// Package tui is git-backtrack's interactive terminal interface.
package tui

import (
	"fmt"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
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

type Model struct {
	state           ViewState
	repo            *gitops.Repository
	commits         []gitops.CommitInfo
	commitIndex     map[plumbing.Hash]int // position in commits; set with setCommits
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
	// editErr and batchErr explain why the edit or batch screen refused
	// the input.
	editErr     string
	batchErr    string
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

	commits, graph, err := loadCommits(repo, currentBranch, options)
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

	m := Model{
		state:           ViewList,
		repo:            repo,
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
	m.setCommits(commits)
	return m
}

// setCommits replaces the listed commits and the index that row rendering
// looks parents up in.
func (m *Model) setCommits(commits []gitops.CommitInfo) {
	m.commits = commits
	m.commitIndex = make(map[plumbing.Hash]int, len(commits))
	for i, commit := range commits {
		m.commitIndex[commit.Hash] = i
	}
}

// loadCommits lists what the overview shows, in the configured order: the
// checked-out branch, or every branch while HEAD is detached, with the graph
// unless options turn it off.
func loadCommits(repo *gitops.Repository, branch string, options Options) ([]gitops.CommitInfo, *gitops.Graph, error) {
	var commits []gitops.CommitInfo
	var graph *gitops.Graph
	var err error
	switch {
	case branch != "" && options.disablesGraph():
		commits, err = repo.ListCommitsFromRefWithStats("refs/heads/"+branch, options.GraphOrder, false)
	case branch != "":
		commits, graph, err = repo.ListCommitsFromRefWithGraphOrderAndStats("refs/heads/"+branch, options.GraphOrder, false)
	case options.disablesGraph():
		commits, err = repo.ListAllCommitsWithStats(options.GraphOrder, false)
	default:
		commits, graph, err = repo.ListAllCommitsWithGraphOrderAndStats(options.GraphOrder, false)
	}
	if graph == nil {
		graph = &gitops.Graph{}
	}
	return commits, graph, err
}

func loadAuthorHistory(repo *gitops.Repository, currentBranch string, fallback []gitops.CommitInfo) []gitops.CommitInfo {
	if currentBranch == "" {
		return fallback
	}
	// Newest authors first, for completion.
	commits, err := repo.ListAllCommitsWithStats(gitops.GraphOrderAuthorDate, false)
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

// refresh reloads the commits and clears the queue, e.g. after a rewrite.
func (m *Model) refresh() tea.Cmd {
	commits, graph, err := loadCommits(m.repo, m.currentBranch, m.options)
	if err != nil {
		m.revertStatus = fmt.Sprintf("Refresh failed, the list may be out of date: %v", err)
		return nil
	}
	preserveLineStats(commits, m.commits)
	m.setCommits(commits)
	m.authorHistory = commits
	m.graph = graph
	m.editQueue = make([]gitops.ForgeChange, 0)
	m.editMap = make(map[string]*gitops.ForgeChange)
	m.undoStack = nil
	m.list.SetItems(commitListItems(commits))
	return tea.Batch(loadAuthorHistoryCmd(m.repo, m.currentBranch, commits), loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex()))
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
