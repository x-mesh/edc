package edc

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// historyNavigator는 탭마다 화면 스택을 따로 둔다. stack은 지금 탭의 스택이고, 다른 탭의 스택은 tabs에 보관한다.
type historyNavigator struct {
	db     *sql.DB
	path   string
	stack  []tea.Model
	tabs   [][]tea.Model
	active int
	notice string
	size   *tea.WindowSizeMsg
}

var historyTabKeys = []string{"runs", "log", "trend", "growth", "overview"}

const historyTabBarHeight = 2

type historyNavigable interface {
	navigate(string, *sql.DB, string) (tea.Model, bool, error)
}

type historyInputCapture interface {
	capturesInput() bool
}

func newHistoryNavigator(db *sql.DB, path string, root historyReviewBrowser) historyNavigator {
	root.hosted = true
	root.extraHelp = "history.list_browser.navigator_help"
	root.snapshotHelp = "history.list_browser.snapshot_navigator_help"
	return historyNavigator{db: db, path: path, stack: []tea.Model{root}, tabs: make([][]tea.Model, len(historyTabKeys))}
}

type historyTabMessage struct {
	title, text   string
	width, height int
}

func newHistoryTabMessage(title, text string) historyTabMessage {
	return historyTabMessage{title: title, text: text, width: 80, height: 24}
}

func (model historyTabMessage) Init() tea.Cmd { return nil }

func (model historyTabMessage) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch value := msg.(type) {
	case tea.WindowSizeMsg:
		model.width, model.height = value.Width, value.Height
	case tea.KeyPressMsg:
		if value.String() == "esc" {
			return model, tea.Quit
		}
	}
	return model, nil
}

func (model historyTabMessage) View() tea.View {
	color := os.Getenv("NO_COLOR") == ""
	lines := []string{historyStrong(model.title, richCyan, color), ""}
	for _, line := range strings.Split(ansi.Wrap(model.text, max(1, model.width), ""), "\n") {
		lines = append(lines, historyTint(line, richGray, color))
	}
	for len(lines) < model.height-1 {
		lines = append(lines, "")
	}
	lines = append(lines, historyReviewKeyHints(T("history.tabs.message_help"), model.width, color)...)
	view := tea.NewView(strings.Join(lines[:min(len(lines), model.height)], "\n"))
	view.AltScreen = true
	return view
}

func (model historyNavigator) childSize() tea.WindowSizeMsg {
	return tea.WindowSizeMsg{Width: model.size.Width, Height: max(1, model.size.Height-historyTabBarHeight)}
}

func (model historyNavigator) buildTab(index int) (tea.Model, error) {
	switch historyTabKeys[index] {
	case "log":
		options := logHistoryOptions{}
		cache := logHistoryCache{}
		snapshot, err := loadLogHistory(options, cache)
		if err != nil {
			return nil, err
		}
		groups, _ := logHistoryGroups(snapshot, options)
		notices := append(append([]string{}, snapshot.Issues...), snapshot.Notices...)
		browser := newLogHistoryBrowser(groups, options, notices)
		browser.load = logHistoryLoaderFor(options, cache)
		return browser, nil
	case "trend":
		targets, err := historyTrendTargets(model.db)
		if err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			return newHistoryTabMessage(T("history.tabs.trend"), T("history.tabs.trend_empty")), nil
		}
		return newHistoryTrendBrowser(model.db, targets, historyTrendOptions{by: "day"}, time.Local), nil
	case "growth":
		growth, err := collectHistoryGrowth(model.db, historyGrowthOptions{}, time.Now())
		if err != nil {
			return nil, err
		}
		child := newHistoryGrowthNavigator(model.db, model.path, historyGrowthOptions{}, growth)
		child.hosted = true
		return child, nil
	case "overview":
		child := newHistoryOverviewBrowser(model.db, model.path, historyOverviewOptions{})
		child.hosted = true
		return child, nil
	}
	return nil, fmt.Errorf("unknown history tab %d", index)
}

// switchTab은 탭을 처음 열 때만 만들고 Init을 부른다. 다시 부르면 같은 seq의 새로 고침이 두 갈래로 돈다.
func (model historyNavigator) switchTab(index int) (historyNavigator, tea.Cmd) {
	if index == model.active {
		return model, nil
	}
	var command tea.Cmd
	if model.tabs[index] == nil {
		child, err := model.buildTab(index)
		if err != nil {
			model.notice = err.Error()
			return model, nil
		}
		if model.size != nil {
			child, _ = child.Update(model.childSize())
		}
		model.tabs[index] = []tea.Model{child}
		command = child.Init()
	}
	model.tabs[model.active] = model.stack
	model.active, model.stack = index, model.tabs[index]
	model.tabs[index] = nil
	return model, command
}

func (model historyNavigator) tabKey(key string) (int, bool) {
	switch key {
	case "tab":
		return (model.active + 1) % len(historyTabKeys), true
	case "shift+tab":
		return (model.active + len(historyTabKeys) - 1) % len(historyTabKeys), true
	}
	if len(key) == 1 && key[0] >= '1' && int(key[0]-'1') < len(historyTabKeys) {
		return int(key[0] - '1'), true
	}
	return 0, false
}

func (model historyNavigator) tabBar(width int) []string {
	color := os.Getenv("NO_COLOR") == ""
	var items []string
	for index, key := range historyTabKeys {
		digit := fmt.Sprint(index + 1)
		item := digit + " " + T("history.tabs."+key)
		if !color {
			if index == model.active {
				item = "[" + item + "]"
			} else {
				item = " " + item + " "
			}
			items = append(items, item)
			continue
		}
		items = append(items, liveKeyHints(item, color, liveHintItem{key: digit, on: index == model.active}))
	}
	line := " " + strings.Join(items, "  ")
	if hint := liveKeyHints(T("history.tabs.help"), color); liveWidth(line)+2+liveWidth(hint) <= width {
		line += strings.Repeat(" ", width-liveWidth(line)-liveWidth(hint)) + hint
	}
	second := historyTint(strings.Repeat("─", max(1, width)), richGray, color)
	if model.notice != "" {
		second = historyTint(historyTerminalText(model.notice), richYellow, color)
	}
	return []string{ansi.Truncate(line, max(1, width), "…"), ansi.Truncate(second, max(1, width), "…")}
}

func (model historyNavigator) current() tea.Model { return model.stack[len(model.stack)-1] }

func (model historyNavigator) Init() tea.Cmd { return model.current().Init() }

func (model historyNavigator) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		captures := false
		if input, ok := model.current().(historyInputCapture); ok {
			captures = input.capturesInput()
		}
		if key.String() == "ctrl+c" || key.String() == "q" && !captures {
			return model, tea.Quit
		}
		model.notice = ""
		if !captures && len(model.stack) == 1 {
			if index, ok := model.tabKey(key.String()); ok && navigatorAtTop(model.current()) {
				return model.switchTab(index)
			}
			if key.String() == "esc" && model.active != 0 && navigatorAtTop(model.current()) {
				return model.switchTab(0)
			}
		}
		if !captures && key.String() == "esc" && len(model.stack) > 1 && navigatorAtTop(model.current()) {
			if _, ok := model.current().(historyReviewBrowser); ok {
				root := model.stack[0].(historyReviewBrowser)
				if root.load != nil {
					if data, err := root.load(); err == nil {
						root.data = data
					} else {
						root.notice, root.noticeSticky = err.Error(), true
					}
					root.resize()
					model.stack[0] = root
				}
			}
			model.stack = model.stack[:len(model.stack)-1]
			return model, nil
		}
		if !captures {
			if child, ok := model.current().(historyNavigable); ok {
				next, handled, err := child.navigate(key.String(), model.db, model.path)
				if err != nil {
					if root, ok := model.current().(historyReviewBrowser); ok {
						root.notice, root.noticeSticky = err.Error(), true
						root.resize()
						model.stack[len(model.stack)-1] = root
					} else if sample, ok := model.current().(historySampleBrowser); ok {
						sample.notice = err.Error()
						sample.resize()
						model.stack[len(model.stack)-1] = sample
					}
					return model, nil
				}
				if next != nil && !handled {
					model.stack[len(model.stack)-1] = next
					return model, nil
				}
				if handled {
					if model.size != nil {
						next, _ = next.Update(model.childSize())
					}
					if sample, ok := next.(historySampleBrowser); ok {
						sample.hosted = true
						next = sample
					}
					if review, ok := next.(historyReviewBrowser); ok {
						review.hosted = true
						next = review
					}
					model.stack = append(model.stack, next)
					return model, next.Init()
				}
			}
		}
		updated, command := model.current().Update(msg)
		model.stack[len(model.stack)-1] = updated
		return model, command
	}
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		model.size = &size
		msg = model.childSize()
	}
	// 숨은 탭도 새로 고침 메시지를 받아야 다시 열었을 때 멈춰 있지 않다.
	var commands []tea.Cmd
	for _, stack := range append([][]tea.Model{model.stack}, model.tabs...) {
		for index, child := range stack {
			updated, command := child.Update(msg)
			stack[index] = updated
			if command != nil {
				commands = append(commands, command)
			}
		}
	}
	return model, tea.Batch(commands...)
}

func navigatorAtTop(model tea.Model) bool {
	switch child := model.(type) {
	case historyReviewBrowser:
		return child.atTop()
	case historySampleBrowser:
		return child.atTop()
	case historyOverviewBrowser:
		return child.atTop()
	case logHistoryBrowser:
		return !child.expanded && !child.detail
	}
	return true
}

func (model historyNavigator) View() tea.View {
	width := 80
	if model.size != nil {
		width = model.size.Width
	}
	view := model.current().View()
	view.Content = strings.Join(append(model.tabBar(width), view.Content), "\n")
	view.AltScreen = true
	return view
}

func runHistoryNavigatorWith(db *sql.DB, path string, options historyOptions) error {
	data, err := historyListReviewData(db, options, time.Now())
	if err != nil {
		return err
	}
	root := newHistoryListBrowser(path, data)
	root.load = func() (historyReviewData, error) { return historyListReviewData(db, options, time.Now()) }
	_, err = tea.NewProgram(newHistoryNavigator(db, path, root), tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout)).Run()
	return err
}
