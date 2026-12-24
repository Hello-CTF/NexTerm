package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/Hello-CTF/NexTerm/internal/terminal/oscfeed"
)

const ScrollbackLines = 100_000

const lineHistoryInitialSize = 256

type lineHistory struct {
	lines []string
	limit int
	head  int
	size  int
}

func newLineHistory(limit int) *lineHistory {
	if limit <= 0 {
		limit = 1
	}
	return &lineHistory{
		lines: make([]string, min(limit, lineHistoryInitialSize)),
		limit: limit,
	}
}

// A nil lineHistory keeps no scrollback: pushes are dropped.
func (h *lineHistory) push(line string) {
	if h == nil {
		return
	}
	if h.size == len(h.lines) && len(h.lines) < h.limit {
		capacity := min(len(h.lines)*2, h.limit)
		lines := make([]string, capacity)
		first := min(h.size, len(h.lines)-h.head)
		copy(lines, h.lines[h.head:h.head+first])
		copy(lines[first:], h.lines[:h.size-first])
		h.lines = lines
		h.head = 0
	}
	capacity := len(h.lines)
	if h.size < capacity {
		h.lines[(h.head+h.size)%capacity] = line
		h.size++
		return
	}
	h.lines[h.head] = line
	h.head = (h.head + 1) % capacity
}

func (h *lineHistory) len() int {
	if h == nil {
		return 0
	}
	return h.size
}

func (h *lineHistory) clear() {
	if h == nil {
		return
	}
	clear(h.lines)
	h.head, h.size = 0, 0
}

func (h *lineHistory) last(n int) []string {
	if h == nil || n <= 0 || h.size == 0 {
		return nil
	}
	if n > h.size {
		n = h.size
	}
	capacity := len(h.lines)
	out := make([]string, 0, n)
	for i := h.size - n; i < h.size; i++ {
		out = append(out, h.lines[(h.head+i)%capacity])
	}
	return out
}

// cell is one screen cell. comb is zero, or one plus the index in the row's marks of the cell's combining runes, which keeps a cell
// at 8 bytes while marks move with their cell wherever cells are copied.
type cell struct {
	r    rune
	comb uint16
	wide bool
	cont bool
}

// row is a line of cells. hi is an exclusive upper bound of the cells that may be non-empty: every cell at index >= hi is the zero
// cell, which lets reset and String skip the blank tail of wide terminals. Code that stores a non-empty cell must call touch.
//
// marks holds the combining runes of the row's cells. An entry whose cell was overwritten stays until reset or compactMarks drops it.
type row struct {
	cells []cell
	hi    int
	marks [][]rune
	// prompt and input are the cell column plus one at which an OSC 133 A
	// (prompt start) or B (prompt end, input start) mark was received on
	// this row; 0 means none. They move with the row when it scrolls and
	// are dropped when the row is reset.
	prompt int
	input  int
}

func newRow(cols int) *row {
	r := &row{cells: make([]cell, cols)}
	r.reset()
	return r
}

func (r *row) reset() {
	clear(r.cells[:min(r.hi, len(r.cells))])
	r.hi = 0
	r.marks = r.marks[:0]
	r.prompt = 0
	r.input = 0
}

// combAt returns the combining runes of the cell at index i.
func (r *row) combAt(i int) []rune {
	if c := r.cells[i].comb; c != 0 {
		return r.marks[c-1]
	}
	return nil
}

// addComb appends a combining rune to the cell at index i, reusing the storage of dropped entries.
func (r *row) addComb(i int, mark rune) {
	c := &r.cells[i]
	if c.comb == 0 {
		if len(r.marks) >= 2*len(r.cells)+8 {
			r.compactMarks()
		}
		n := len(r.marks)
		if n < cap(r.marks) {
			r.marks = r.marks[:n+1]
			r.marks[n] = r.marks[n][:0]
		} else {
			r.marks = append(r.marks, nil)
		}
		c.comb = uint16(n + 1)
	}
	r.marks[c.comb-1] = append(r.marks[c.comb-1], mark)
}

// compactMarks drops the entries no cell refers to any more.
func (r *row) compactMarks() {
	live := make([][]rune, 0, len(r.marks))
	for i := range r.cells {
		if c := &r.cells[i]; c.comb != 0 {
			live = append(live, r.marks[c.comb-1])
			c.comb = uint16(len(live))
		}
	}
	r.marks = live
}

// touch records that the cell at index i may now be non-empty.
func (r *row) touch(i int) {
	if i >= r.hi {
		r.hi = i + 1
	}
}

func (r *row) resize(cols int) {
	if cols == len(r.cells) {
		return
	}
	cells := make([]cell, cols)
	copy(cells, r.cells)
	r.cells = cells
	r.hi = min(r.hi, cols)
	r.prompt = min(r.prompt, cols+1)
	r.input = min(r.input, cols+1)
	r.normalizeWide()
}

func (r *row) normalizeWide() {
	for i := range r.cells {
		if r.cells[i].wide && (i+1 >= len(r.cells) || !r.cells[i+1].cont) {
			r.cells[i] = cell{}
		}
		if r.cells[i].cont && (i == 0 || !r.cells[i-1].wide) {
			r.cells[i] = cell{}
		}
	}
}

func (r *row) String() string {
	last := -1
	for i := min(r.hi, len(r.cells)) - 1; i >= 0; i-- {
		c := &r.cells[i]
		if c.cont {
			continue
		}
		if (c.r != 0 && c.r != ' ') || c.comb != 0 {
			last = i
			break
		}
	}
	if last < 0 {
		return ""
	}
	// Fast path: plain single-byte cells map one-to-one onto bytes.
	buf := make([]byte, 0, last+1)
	for i := 0; i <= last; i++ {
		c := &r.cells[i]
		if c.cont || c.comb != 0 || c.wide || c.r >= utf8.RuneSelf {
			return r.stringSlow(last)
		}
		if c.r == 0 {
			buf = append(buf, ' ')
		} else {
			buf = append(buf, byte(c.r))
		}
	}
	return string(buf)
}

func (r *row) stringSlow(last int) string {
	var b strings.Builder
	b.Grow(last + 1)
	for i := 0; i <= last; i++ {
		c := &r.cells[i]
		if c.cont {
			if i > 0 && r.cells[i-1].wide {
				continue
			}
			b.WriteByte(' ')
			continue
		}
		if c.r == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(c.r)
		}
		for _, cr := range r.combAt(i) {
			b.WriteRune(cr)
		}
	}
	return b.String()
}

type cursorState struct {
	r, c        int
	wrapPending bool
}

type grid struct {
	rows []*row
	// saved is the cursor DECSC stored on this screen; the main and the alternate screen each have their own.
	saved cursorState
}

func newGrid(cols, rows int) *grid {
	g := &grid{rows: make([]*row, rows)}
	for i := range g.rows {
		g.rows[i] = newRow(cols)
	}
	return g
}

// resize follows xterm.js: a shorter screen first drops the rows below the cursor, then moves rows from the top to the
// history. cur and the saved cursor stay on their text. A taller screen gets empty rows at the bottom: the history holds
// plain text only, so rows do not come back from it.
func (g *grid) resize(cols, rows int, history *lineHistory, cur *cursorState) {
	for _, r := range g.rows {
		r.resize(cols)
	}
	if drop := len(g.rows) - rows; drop > 0 {
		top := max(0, drop-(len(g.rows)-1-cur.r))
		for _, r := range g.rows[:top] {
			history.push(r.String())
		}
		g.rows = append([]*row(nil), g.rows[top:top+rows]...)
		cur.r -= top
		g.saved.r -= top
	}
	for len(g.rows) < rows {
		g.rows = append(g.rows, newRow(cols))
	}
	for _, c := range []*cursorState{cur, &g.saved} {
		c.r = clamp(c.r, 0, rows-1)
		c.c = clamp(c.c, 0, cols-1)
	}
}

type screen struct {
	parser *ansi.Parser
	// oscs collects OSC strings so a UTF-8 title byte cannot end them early.
	oscs *oscfeed.Feeder
	cols int
	rows int
	grid *grid
	main *grid
	alt  bool

	cur cursorState
	// savedMain is the cursor the main screen had when the alternate one replaced it.
	savedMain    cursorState
	scrollTop    int
	scrollBot    int
	autoWrap     bool
	origin       bool
	insert       bool
	g0dec, g1dec bool
	glG1         bool

	history   *lineHistory
	responses []byte
	title     string
}

// maxOSCTitleBytes bounds a tracked window title; longer payloads are
// rejected whole so the previous title stays. The collected OSC data is
// bounded at oscDataLimit so oversized OSC floods cannot grow memory.
const maxOSCTitleBytes = 4096

// oscDataLimit still holds a title at maxOSCTitleBytes with its command
// prefix; a longer payload is cut there and then rejected whole.
const oscDataLimit = 8 * 1024

func newScreen(cols, rows, history int) *screen {
	s := &screen{
		cols:      cols,
		rows:      rows,
		grid:      newGrid(cols, rows),
		scrollBot: rows - 1,
		autoWrap:  true,
		history:   newLineHistory(history),
	}
	s.parser = ansi.NewParser()
	s.parser.SetDataSize(64 * 1024)
	s.parser.SetHandler(ansi.Handler{
		Print:     s.print,
		Execute:   s.execute,
		HandleCsi: s.csi,
		HandleEsc: s.esc,
	})
	s.oscs = oscfeed.New(s.parser, oscDataLimit, s.osc)
	return s
}

// osc tracks dynamic window titles and shell-integration prompt marks.
// OSC 0 sets the icon name and window title; OSC 2 sets the window title.
// The data still carries the "N;" command prefix.
func (s *screen) osc(cmd int, data []byte) {
	if cmd == 133 {
		s.promptMark(data)
		return
	}
	if cmd != 0 && cmd != 2 {
		return
	}
	_, rest, found := bytes.Cut(data, []byte(";"))
	if !found || len(rest) > maxOSCTitleBytes {
		return
	}
	s.title = strings.ToValidUTF8(string(rest), "�")
}

// promptMark records where the shell said its prompt starts (OSC 133;A) and
// where the prompt ends and typed input begins (OSC 133;B), so the input line
// can be told apart from prompt decoration. C (command output starts) and D
// (command finished) end the input line and drop both marks.
func (s *screen) promptMark(data []byte) {
	_, rest, found := bytes.Cut(data, []byte(";"))
	if !found || len(rest) == 0 {
		return
	}
	if len(rest) > 1 && rest[1] != ';' {
		return
	}
	col := s.cur.c + 1
	if s.cur.wrapPending {
		// The next printed cell lands on the following row; a column past the
		// row's last cell says the input starts after this row.
		col = s.cols + 1
	}
	switch rest[0] {
	case 'A':
		s.clearPromptMarks()
		s.grid.rows[s.cur.r].prompt = col
	case 'B':
		for _, r := range s.grid.rows {
			r.input = 0
		}
		s.grid.rows[s.cur.r].input = col
	case 'C', 'D':
		s.clearPromptMarks()
	}
}

func (s *screen) clearPromptMarks() {
	for _, r := range s.grid.rows {
		r.prompt = 0
		r.input = 0
	}
}

// promptMarks returns the prompt-start and input-start marks still visible
// on the grid.
func (s *screen) promptMarks() (prompt, input ScreenMark) {
	for index, r := range s.grid.rows {
		if r.prompt > 0 {
			prompt = ScreenMark{Row: index, Col: r.prompt - 1, Set: true}
		}
		if r.input > 0 {
			input = ScreenMark{Row: index, Col: r.input - 1, Set: true}
		}
	}
	return prompt, input
}

func (s *screen) write(p []byte) {
	s.oscs.Write(p)
}

func (s *screen) takeResponses() []byte {
	if len(s.responses) == 0 {
		return nil
	}
	out := s.responses
	s.responses = nil
	return out
}

func (s *screen) text() string {
	var b strings.Builder
	for i, r := range s.grid.rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(r.String())
	}
	return b.String()
}

func (s *screen) cursor() (row, col int) { return s.cur.r, s.cur.c }

func (s *screen) size() (cols, rows int) { return s.cols, s.rows }

func (s *screen) altScreen() bool { return s.alt }

func (s *screen) scrollbackLen() int { return s.history.len() }

func (s *screen) historyLines(n int) []string { return s.history.last(n) }

func (s *screen) resize(cols, rows int) {
	if s.main == nil {
		s.grid.resize(cols, rows, s.history, &s.cur)
	} else {
		s.grid.resize(cols, rows, nil, &s.cur)
		s.main.resize(cols, rows, s.history, &s.savedMain)
	}
	s.cols, s.rows = cols, rows
	s.cur.wrapPending = false
	s.scrollTop, s.scrollBot = 0, rows-1
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *screen) print(r rune) {
	if s.glG1 && s.g1dec || !s.glG1 && s.g0dec {
		if mapped, ok := decGraphics[r]; ok {
			r = mapped
		}
	}
	if r < 0x80 {
		s.put(r, 1)
		return
	}
	w := RuneWidth(r)
	if w <= 0 {
		s.putCombining(r)
		return
	}
	s.put(r, w)
}

const maxCombiningRunes = 8

func (s *screen) putCombining(r rune) {
	targetR, targetC := s.cur.r, s.cur.c
	if !s.cur.wrapPending && targetC > 0 {
		targetC--
	}
	row := s.grid.rows[targetR]
	if row.cells[targetC].cont && targetC > 0 {
		targetC--
	}
	if len(row.combAt(targetC)) >= maxCombiningRunes {
		return
	}
	row.touch(targetC)
	row.addComb(targetC, r)
}

func (r *row) clearPairAt(c int) {
	if c < 0 || c >= len(r.cells) {
		return
	}
	switch {
	case r.cells[c].cont:
		if c > 0 && r.cells[c-1].wide {
			r.cells[c-1] = cell{}
		}
	case r.cells[c].wide:
		if c+1 < len(r.cells) && r.cells[c+1].cont {
			r.cells[c+1] = cell{}
		}
	}
}

func (s *screen) put(r rune, width int) {
	if s.cur.wrapPending && s.autoWrap {
		s.wrap()
	}
	if width == 2 && s.cur.c == s.cols-1 {
		if s.autoWrap {
			row := s.grid.rows[s.cur.r]
			row.clearPairAt(s.cur.c)
			row.cells[s.cur.c] = cell{}
			s.wrap()
		} else {
			width = 1
		}
	}
	if s.insert {
		s.insertChars(width)
	}
	row := s.grid.rows[s.cur.r]
	row.clearPairAt(s.cur.c)
	if width == 2 && s.cur.c+1 < s.cols {
		row.clearPairAt(s.cur.c + 1)
	}
	c := &row.cells[s.cur.c]
	c.r, c.comb, c.wide, c.cont = r, 0, width == 2, false
	row.touch(s.cur.c)
	if width == 2 && s.cur.c+1 < s.cols {
		row.touch(s.cur.c + 1)
		next := &row.cells[s.cur.c+1]
		next.r, next.comb, next.wide, next.cont = 0, 0, false, true
	}
	next := s.cur.c + width
	switch {
	case next >= s.cols && s.autoWrap:
		s.cur.c = s.cols - 1
		s.cur.wrapPending = true
	case next >= s.cols:
		s.cur.c = s.cols - 1
	default:
		s.cur.c = next
	}
}

func (s *screen) wrap() {
	s.cur.wrapPending = false
	s.cur.c = 0
	s.lineFeed()
}

func (s *screen) lineFeed() {
	s.cur.wrapPending = false
	if s.cur.r == s.scrollBot {
		s.scrollUp(1)
	} else if s.cur.r < s.rows-1 {
		s.cur.r++
	}
}

func (s *screen) scrollUp(n int) {
	n = min(n, s.scrollBot-s.scrollTop+1)
	fullRegion := s.scrollTop == 0 && s.scrollBot == s.rows-1
	for i := 0; i < n; i++ {
		off := s.grid.rows[s.scrollTop]
		if fullRegion && !s.alt && s.history != nil {
			s.history.push(off.String())
		}
		copy(s.grid.rows[s.scrollTop:s.scrollBot], s.grid.rows[s.scrollTop+1:s.scrollBot+1])
		s.grid.rows[s.scrollBot] = off
		off.reset()
	}
}

func (s *screen) scrollDown(n int) {
	n = min(n, s.scrollBot-s.scrollTop+1)
	for i := 0; i < n; i++ {
		off := s.grid.rows[s.scrollBot]
		copy(s.grid.rows[s.scrollTop+1:s.scrollBot+1], s.grid.rows[s.scrollTop:s.scrollBot])
		s.grid.rows[s.scrollTop] = off
		off.reset()
	}
}

func (s *screen) execute(b byte) {
	switch b {
	case '\r':
		s.cur.c = 0
		s.cur.wrapPending = false
	case '\n', '\v', '\f':
		s.lineFeed()
	case '\b':
		if s.cur.wrapPending {
			s.cur.wrapPending = false
		} else if s.cur.c > 0 {
			s.cur.c--
		}
	case '\t':
		s.cur.c = min((s.cur.c/8+1)*8, s.cols-1)
		s.cur.wrapPending = false
	case 0x0e:
		s.glG1 = true
	case 0x0f:
		s.glG1 = false
	}
}

func param(params ansi.Params, i, def int) int {
	n, _, ok := params.Param(i, def)
	if !ok {
		return def
	}
	return n
}

func count(params ansi.Params, i int) int {
	if n := param(params, i, 1); n > 0 {
		return n
	}
	return 1
}

func (s *screen) csi(cmd ansi.Cmd, params ansi.Params) {
	switch cmd {
	case 'A':
		s.moveCursor(s.cur.r-count(params, 0), s.cur.c)
	case 'B':
		s.moveCursor(s.cur.r+count(params, 0), s.cur.c)
	case 'C':
		s.moveCursor(s.cur.r, s.cur.c+count(params, 0))
	case 'D':
		s.moveCursor(s.cur.r, s.cur.c-count(params, 0))
	case 'E':
		s.moveCursor(s.cur.r+count(params, 0), 0)
	case 'F':
		s.moveCursor(s.cur.r-count(params, 0), 0)
	case 'G', '`':
		s.moveCursor(s.cur.r, count(params, 0)-1)
	case 'H', 'f':
		s.absoluteCursor(count(params, 0)-1, count(params, 1)-1)
	case 'd':
		s.absoluteCursor(count(params, 0)-1, s.cur.c)
	case 'J':
		s.eraseDisplay(param(params, 0, 0))
	case 'K':
		s.eraseLine(param(params, 0, 0))
	case 'L':
		s.insertLines(count(params, 0))
	case 'M':
		s.deleteLines(count(params, 0))
	case 'P':
		s.deleteChars(count(params, 0))
	case '@':
		s.insertChars(count(params, 0))
	case 'X':
		s.eraseChars(count(params, 0))
	case 'S':
		s.scrollUp(count(params, 0))
	case 'T':
		s.scrollDown(count(params, 0))
	case 'r':
		s.setScrollRegion(params)
	case 'h':
		if param(params, 0, 0) == 4 {
			s.insert = true
		}
	case 'l':
		if param(params, 0, 0) == 4 {
			s.insert = false
		}
	case 's':
		s.grid.saved = s.cur
	case 'u':
		s.cur = s.grid.saved
		s.clampCursor()
	case 'n':
		s.deviceStatus(param(params, 0, 0))
	case 'c':
		s.responses = append(s.responses, "\x1b[?62;1;6;22c"...)
	case ansi.Cmd(ansi.Command('?', 0, 'h')):
		s.decMode(params, true)
	case ansi.Cmd(ansi.Command('?', 0, 'l')):
		s.decMode(params, false)
	}
}

func (s *screen) clampCursor() {
	if s.origin {
		s.cur.r = clamp(s.cur.r, s.scrollTop, s.scrollBot)
	} else {
		s.cur.r = clamp(s.cur.r, 0, s.rows-1)
	}
	s.cur.c = clamp(s.cur.c, 0, s.cols-1)
}

func (s *screen) moveCursor(r, c int) {
	s.cur.r, s.cur.c = r, c
	s.clampCursor()
	s.cur.wrapPending = false
}

func (s *screen) absoluteCursor(r, c int) {
	if s.origin {
		r += s.scrollTop
	}
	s.moveCursor(r, c)
}

func (s *screen) eraseDisplay(mode int) {
	switch mode {
	case 0:
		s.eraseLine(0)
		for r := s.cur.r + 1; r < s.rows; r++ {
			s.grid.rows[r].reset()
		}
	case 1:
		s.eraseLine(1)
		for r := 0; r < s.cur.r; r++ {
			s.grid.rows[r].reset()
		}
	case 2:
		for _, r := range s.grid.rows {
			r.reset()
		}
	case 3:
		s.history.clear()
	}
}

func (s *screen) eraseLine(mode int) {
	row := s.grid.rows[s.cur.r]
	switch mode {
	case 0:
		for c := s.cur.c; c < s.cols; c++ {
			row.cells[c] = cell{}
		}
		row.normalizeWide()
	case 1:
		for c := 0; c <= s.cur.c && c < s.cols; c++ {
			row.cells[c] = cell{}
		}
		row.normalizeWide()
	case 2:
		row.reset()
	}
}

func (s *screen) insertLines(n int) {
	if s.cur.r < s.scrollTop || s.cur.r > s.scrollBot {
		return
	}
	for i := 0; i < n && i < s.scrollBot-s.cur.r+1; i++ {
		off := s.grid.rows[s.scrollBot]
		copy(s.grid.rows[s.cur.r+1:s.scrollBot+1], s.grid.rows[s.cur.r:s.scrollBot])
		s.grid.rows[s.cur.r] = off
		off.reset()
	}
}

func (s *screen) deleteLines(n int) {
	if s.cur.r < s.scrollTop || s.cur.r > s.scrollBot {
		return
	}
	for i := 0; i < n && i < s.scrollBot-s.cur.r+1; i++ {
		off := s.grid.rows[s.cur.r]
		copy(s.grid.rows[s.cur.r:s.scrollBot], s.grid.rows[s.cur.r+1:s.scrollBot+1])
		s.grid.rows[s.scrollBot] = off
		off.reset()
	}
}

func (s *screen) deleteChars(n int) {
	row := s.grid.rows[s.cur.r]
	cells := row.cells[s.cur.c:]
	n = min(n, len(cells))
	copy(cells, cells[n:])
	for i := len(cells) - n; i < len(cells); i++ {
		cells[i] = cell{}
	}
	row.normalizeWide()
}

func (s *screen) insertChars(n int) {
	row := s.grid.rows[s.cur.r]
	cells := row.cells[s.cur.c:]
	n = min(n, len(cells))
	if row.hi > s.cur.c {
		row.hi = min(row.hi+n, len(row.cells))
	}
	copy(cells[n:], cells[:len(cells)-n])
	for i := 0; i < n; i++ {
		cells[i] = cell{}
	}
	row.normalizeWide()
}

func (s *screen) eraseChars(n int) {
	row := s.grid.rows[s.cur.r]
	for i := 0; i < n && s.cur.c+i < s.cols; i++ {
		row.cells[s.cur.c+i] = cell{}
	}
	row.normalizeWide()
}

func (s *screen) setScrollRegion(params ansi.Params) {
	top := count(params, 0)
	bot := param(params, 1, s.rows)
	if top < 1 {
		top = 1
	}
	if bot > s.rows {
		bot = s.rows
	}
	if top >= bot {
		s.scrollTop, s.scrollBot = 0, s.rows-1
	} else {
		s.scrollTop, s.scrollBot = top-1, bot-1
	}
	s.absoluteCursor(0, 0)
}

func (s *screen) deviceStatus(n int) {
	switch n {
	case 5:
		s.responses = append(s.responses, "\x1b[0n"...)
	case 6:
		s.responses = append(s.responses, fmt.Sprintf("\x1b[%d;%dR", s.cur.r+1, s.cur.c+1)...)
	}
}

func (s *screen) decMode(params ansi.Params, set bool) {
	params.ForEach(0, func(_, mode int, _ bool) {
		switch mode {
		case 6:
			s.origin = set
			s.absoluteCursor(0, 0)
		case 7:
			s.autoWrap = set
		case 47, 1047:
			s.setAltScreen(set, false)
		case 1048:
			if set {
				s.grid.saved = s.cur
			} else {
				s.cur = s.grid.saved
				s.clampCursor()
			}
		case 1049:
			s.setAltScreen(set, true)
		}
	})
}

func (s *screen) setAltScreen(on, saveCursor bool) {
	if on == s.alt {
		return
	}
	if on {
		s.savedMain = s.cur
		if saveCursor {
			s.cur = cursorState{}
		}
		s.main = s.grid
		s.grid = newGrid(s.cols, s.rows)
		s.alt = true
	} else {
		s.grid = s.main
		s.main = nil
		s.alt = false
		if saveCursor {
			s.cur = s.savedMain
			s.clampCursor()
		}
	}
}

func (s *screen) esc(cmd ansi.Cmd) {
	switch cmd {
	case '7':
		s.grid.saved = s.cur
	case '8':
		s.cur = s.grid.saved
		s.clampCursor()
	case 'D':
		s.lineFeed()
	case 'M':
		if s.cur.r == s.scrollTop {
			s.scrollDown(1)
		} else if s.cur.r > 0 {
			s.cur.r--
		}
	case 'E':
		s.cur.c = 0
		s.lineFeed()
	case 'c':
		s.ris()
	case ansi.Cmd(ansi.Command(0, '(', '0')):
		s.g0dec = true
	case ansi.Cmd(ansi.Command(0, ')', '0')):
		s.g1dec = true
	case ansi.Cmd(ansi.Command(0, '(', 'A')), ansi.Cmd(ansi.Command(0, '(', 'B')):
		s.g0dec = false
	case ansi.Cmd(ansi.Command(0, ')', 'A')), ansi.Cmd(ansi.Command(0, ')', 'B')):
		s.g1dec = false
	}
}

func (s *screen) ris() {
	alt := s.alt
	s.grid = newGrid(s.cols, s.rows)
	if alt {
		s.main = newGrid(s.cols, s.rows)
	}
	s.cur = cursorState{}
	s.savedMain = cursorState{}
	s.scrollTop, s.scrollBot = 0, s.rows-1
	s.autoWrap = true
	s.origin = false
	s.insert = false
	s.g0dec, s.g1dec = false, false
	s.glG1 = false
}

var decGraphics = map[rune]rune{
	'`': '◆', 'a': '▒', 'b': '␉', 'c': '␌', 'd': '␍',
	'e': '␊', 'f': '°', 'g': '±', 'h': '␤', 'i': '␋',
	'j': '┘', 'k': '┐', 'l': '┌', 'm': '└', 'n': '┼',
	'o': '⎺', 'p': '⎻', 'q': '─', 'r': '⎼', 's': '⎽',
	't': '├', 'u': '┤', 'v': '┴', 'w': '┬', 'x': '│',
	'y': '⩽', 'z': '⩾', '{': 'π', '|': '≠', '}': '£',
	'~': '·',
}
