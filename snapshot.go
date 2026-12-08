package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// WhatsApp-style snapshot renderer: draws chat lists and conversation threads
// as PNGs from the local database. Pure Go — no browser or UI needed.

var (
	colHeader = color.RGBA{0x07, 0x5e, 0x54, 0xff}
	colBg     = color.RGBA{0xec, 0xe5, 0xdd, 0xff}
	colRowBg  = color.RGBA{0xff, 0xff, 0xff, 0xff}
	colText   = color.RGBA{0x11, 0x1b, 0x21, 0xff}
	colSub    = color.RGBA{0x66, 0x77, 0x81, 0xff}
	colMe     = color.RGBA{0xdc, 0xf8, 0xc6, 0xff}
	colAccent = color.RGBA{0x25, 0xd3, 0x66, 0xff}
	colAvatar = color.RGBA{0x6a, 0x71, 0x75, 0xff}
	colWhite  = color.RGBA{0xff, 0xff, 0xff, 0xff}
)

type snapshotFonts struct {
	reg13, reg12, reg10, bold15, bold13 font.Face
}

func loadSnapshotFonts() (*snapshotFonts, error) {
	reg, err := opentype.Parse(goregular.TTF)
	if err != nil {
		return nil, err
	}
	bold, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return nil, err
	}
	mk := func(f *opentype.Font, size float64) font.Face {
		face, _ := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72})
		return face
	}
	return &snapshotFonts{
		reg13: mk(reg, 13), reg12: mk(reg, 12), reg10: mk(reg, 10),
		bold15: mk(bold, 15), bold13: mk(bold, 13),
	}, nil
}

func drawer(dst *image.RGBA, f font.Face, c color.RGBA) *font.Drawer {
	return &font.Drawer{Dst: dst, Src: image.NewUniform(c), Face: f}
}

func measure(d *font.Drawer, s string) int {
	return d.MeasureString(s).Ceil()
}

// fitText wraps s into lines that fit maxw pixels.
func fitText(d *font.Drawer, s string, maxw int) []string {
	var lines []string
	for _, para := range strings.Split(sanitizeSnapshot(s), "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			lines = append(lines, "")
			continue
		}
		cur := words[0]
		for _, w := range words[1:] {
			if measure(d, cur+" "+w) <= maxw {
				cur += " " + w
			} else {
				lines = append(lines, cur)
				cur = w
			}
		}
		lines = append(lines, cur)
	}
	return lines
}

// sanitizeSnapshot strips control characters and non-Latin glyphs (emoji,
// CJK) that the bundled font cannot render.
func sanitizeSnapshot(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || (unicode.IsPrint(r) && r < 0x2000) {
			return r
		}
		return -1
	}, s)
}

func drawText(dst *image.RGBA, d *font.Drawer, x, y int, s string) {
	d.Dot = fixed.P(x, y)
	d.DrawString(s)
}

func fillRect(dst *image.RGBA, r image.Rectangle, c color.RGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			dst.Set(x, y, c)
		}
	}
}

func fillCircle(dst *image.RGBA, cx, cy, r int, c color.RGBA) {
	for y := -r; y <= r; y++ {
		for x := -r; x <= r; x++ {
			if x*x+y*y <= r*r {
				dst.Set(cx+x, cy+y, c)
			}
		}
	}
}

func snapshotPath(cfg Config, name string) (string, error) {
	dir := filepath.Join(cfg.StoreDir, "media", "snapshots")
	if err := mkdirPrivate(dir); err != nil {
		return "", err
	}
	p := filepath.Join(dir, name+"_"+time.Now().Format("20060102_150405")+".png")
	if abs, err := filepath.Abs(p); err == nil {
		return abs, nil
	}
	return p, nil
}

// renderChatList draws a WhatsApp-style chat list of the most recent chats.
func renderChatList(cfg Config, s *Store, connected bool, ownUser string, limit int) (string, error) {
	fonts, err := loadSnapshotFonts()
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	var chats []map[string]any
	const batch = 50
	for page := 0; len(chats) < limit; page++ {
		rows, err := s.ListChats(ctx, "", batch, page, true, "last_active")
		if err != nil {
			return "", err
		}
		for _, c := range rows {
			if jid, _ := c["jid"].(string); cfg.chatAllowed(jid) {
				chats = append(chats, c)
			}
			if len(chats) == limit {
				break
			}
		}
		if len(rows) < batch {
			break
		}
	}

	const w, rowH, headerH = 420, 68, 72
	h := headerH + rowH*len(chats) + 34
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fillRect(img, image.Rect(0, 0, w, h), colBg)
	fillRect(img, image.Rect(0, 0, w, headerH), colHeader)

	state := "disconnected"
	stateCol := color.RGBA{0xff, 0xa0, 0x00, 0xff}
	if connected {
		state, stateCol = "connected", colAccent
	}
	drawText(img, drawer(img, fonts.bold15, colWhite), 16, 32, "WhatsApp")
	drawText(img, drawer(img, fonts.reg10, colWhite), 16, 52, "linked as "+ownUser)
	drawText(img, drawer(img, fonts.bold13, stateCol), w-90, 40, state)

	regD := drawer(img, fonts.reg13, colSub)
	for i, c := range chats {
		top := headerH + i*rowH
		fillRect(img, image.Rect(0, top, w, top+rowH), colRowBg)
		fillRect(img, image.Rect(0, top, w, top+1), color.RGBA{0xe9, 0xe9, 0xe9, 0xff})

		jid, _ := c["jid"].(string)
		name := strings.TrimSpace(fmt.Sprint(c["name"]))
		if name == "" {
			name = jid
		}
		fillCircle(img, 34, top+rowH/2, 20, colAvatar)
		drawText(img, drawer(img, fonts.bold15, colWhite), 26, top+rowH/2+6, strings.ToUpper(string([]rune(name)[0])))

		lm, _ := c["last_message"].(map[string]any)
		preview := ""
		var ts int64
		if lm != nil {
			preview = fmt.Sprint(lm["content"])
			if me, _ := lm["is_from_me"].(bool); me && preview != "" {
				preview = "You: " + preview
			}
			if mt, _ := lm["message_type"].(string); mt != "text" {
				preview = "[" + mt + "] " + preview
			}
			if t, ok := lm["timestamp"].(string); ok && t != "" {
				if tt, err := time.Parse(time.RFC3339, t); err == nil {
					ts = tt.Unix()
				}
			}
		}
		nameD := drawer(img, fonts.bold13, colText)
		drawText(img, nameD, 66, top+22, cutToFit(nameD, name, w-160))
		prevD := drawer(img, fonts.reg12, colSub)
		drawText(img, prevD, 66, top+44, cutToFit(prevD, preview, w-160))
		if ts > 0 {
			drawText(img, regD, w-74, top+22, shortTime(ts))
		}
		unread, mentions, err := s.unreadCounts(ctx, jid)
		if err != nil {
			return "", err
		}
		if unread > 0 {
			badge := fmt.Sprintf("%d", unread)
			if mentions > 0 {
				badge += fmt.Sprintf(" @%d", mentions)
			}
			drawText(img, drawer(img, fonts.bold13, colAccent), w-74, top+45, badge)
		}
	}

	footD := drawer(img, fonts.reg10, colSub)
	drawText(img, footD, 12, h-12, fmt.Sprintf("mcp-whatsapp snapshot • %d chats shown • %s", len(chats), time.Now().Format("2006-01-02 15:04")))

	return writeSnapshot(cfg, img, "chatlist")
}

// renderThread draws the last messages of one chat as WhatsApp bubbles.
func renderThread(cfg Config, s *Store, chatJID string, limit int) (string, error) {
	fonts, err := loadSnapshotFonts()
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	chat, err := s.GetChat(ctx, chatJID, false)
	if err != nil {
		return "", err
	}
	rows, err := s.ListMessages(ctx, "", "", "", chatJID, "", limit, 0)
	if err != nil {
		return "", err
	}
	// oldest first, like reading a chat
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	name := strings.TrimSpace(fmt.Sprint(chat["name"]))
	if name == "" {
		name = chatJID
	}
	isGroup := strings.HasSuffix(chatJID, "@g.us")

	const w, maxBubbleW = 460, 320
	pad, margin := 8, 10

	type block struct {
		text   string
		label  string
		when   string
		fromMe bool
		lines  []string
	}
	var blocks []block
	for _, m := range rows {
		content := m.Content
		if m.Deleted {
			content = "message deleted"
		}
		if m.Caption != "" {
			content = strings.TrimSpace(content + " | " + m.Caption)
		}
		if m.MediaType != "" {
			content = "[" + m.MediaType + "] " + content
		}
		if m.Edited {
			content += " (edited)"
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		b := block{fromMe: m.IsFromMe, when: shortTime(m.Timestamp), text: content}
		if isGroup && !m.IsFromMe {
			b.label = m.SenderName
			if b.label == "" {
				b.label = jidUserPart(m.Sender)
			}
		}
		blocks = append(blocks, b)
	}

	// Pre-wrap using a scratch drawer to compute heights.
	scratch := image.NewRGBA(image.Rect(0, 0, w, 10))
	textScratch := drawer(scratch, fonts.reg13, colText)
	for i := range blocks {
		blocks[i].lines = fitText(textScratch, blocks[i].text, maxBubbleW-2*pad)
	}
	bubbleH := func(b block) int {
		h := pad + 17*len(b.lines) + 12 // bottom slack for the time stamp
		if b.label != "" {
			h += 15
		}
		return h
	}

	headerH, footerH := 64, 32
	total := headerH + margin
	for _, b := range blocks {
		total += bubbleH(b) + margin
	}
	total += footerH

	img := image.NewRGBA(image.Rect(0, 0, w, total))
	fillRect(img, image.Rect(0, 0, w, total), colBg)
	fillRect(img, image.Rect(0, 0, w, headerH), colHeader)
	titleD := drawer(img, fonts.bold15, colWhite)
	drawText(img, titleD, 16, 32, cutToFit(titleD, name, w-120))
	drawText(img, drawer(img, fonts.reg10, colWhite), 16, 52, fmt.Sprintf("last %d messages", len(blocks)))

	textD := drawer(img, fonts.reg13, colText)
	labelD := drawer(img, fonts.bold13, colAccent)
	whenD := drawer(img, fonts.reg10, colSub)
	y := headerH + margin
	for _, b := range blocks {
		bubbleW := maxBubbleW
		for _, l := range b.lines {
			if lw := measure(textD, l); lw+2*pad < bubbleW {
				bubbleW = lw + 2*pad
			}
		}
		bh := bubbleH(b)
		bx := margin
		if b.fromMe {
			bx = w - margin - bubbleW
		}
		bg := colWhite
		if b.fromMe {
			bg = colMe
		}
		fillRect(img, image.Rect(bx, y, bx+bubbleW, y+bh), bg)
		ly := y + pad + 10
		if b.label != "" {
			drawText(img, labelD, bx+pad, ly, cutToFit(labelD, b.label, bubbleW-2*pad))
			ly += 15
		}
		for _, l := range b.lines {
			drawText(img, textD, bx+pad, ly, l)
			ly += 17
		}
		drawText(img, whenD, bx+bubbleW-38, y+bh-5, b.when)
		y += bh + margin
	}
	footD := drawer(img, fonts.reg10, colSub)
	drawText(img, footD, 12, total-10, fmt.Sprintf("mcp-whatsapp snapshot • %s • %s", name, time.Now().Format("2006-01-02 15:04")))

	return writeSnapshot(cfg, img, "thread")
}

func writeSnapshot(cfg Config, img *image.RGBA, kind string) (string, error) {
	p, err := snapshotPath(cfg, kind)
	if err != nil {
		return "", err
	}
	f, err := os.Create(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		return "", err
	}
	os.Chmod(p, 0600)
	return p, nil
}

func cutToFit(d *font.Drawer, s string, maxw int) string {
	s = sanitizeSnapshot(s)
	if measure(d, s) <= maxw {
		return s
	}
	for len(s) > 1 && measure(d, s+"…") > maxw {
		s = s[:len(s)-1]
	}
	return strings.TrimRight(s, " ") + "…"
}

func shortTime(ts int64) string {
	t := time.Unix(ts, 0).Local()
	if time.Since(t) < 24*time.Hour {
		return t.Format("15:04")
	}
	return t.Format("02/01")
}
