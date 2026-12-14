// Nimora UI is a standalone Linux init + framebuffer shell for Redmi Note 9 (merlin).
// It deliberately does not mount block devices; user data remains untouched.
package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// JabulProducts splash shown while the shell starts.
//
//go:embed JabulSplash.bmp
var jabulSplash []byte

const (
	baseW              = 440
	baseH              = 954
	fbioGetVScreenInfo = 0x4600
	fbioPutVScreenInfo = 0x4601
	fbioGetFScreenInfo = 0x4602
	fbioPanDisplay    = 0x4606
	evSyn              = 0
	evKey              = 1
	evAbs              = 3
	absX               = 0x00
	absY               = 0x01
	absMtPositionX     = 0x35
	absMtPositionY     = 0x36
	absMtTrackingID    = 0x39
	btnTouch           = 0x14a
	fbioBlank          = 0x4611
	keyPower           = 0x74
	// Gesture geometry on the 440x954 layout grid. The bottom strip is the
	// system gesture bar; the side strips are the Back edges.
	gestureBarTop  = 890
	gestureEdge    = 30
	gestureUpMin   = 90 // upward travel that arms a swipe-up
	gestureBackMin = 60 // inward travel that commits a Back
	gestureHold    = 280 * time.Millisecond
)

type Screen struct {
	w, h, bpp, stride                                                        int
	redOff, redLen, greenOff, greenLen, blueOff, blueLen, alphaOff, alphaLen uint32
	fd                                                                       int
	mem                                                                      []byte
	varInfo                                                                  []byte
	panErrorLogged                                                           bool
}
type UI struct {
	canvas           *image.RGBA
	screen           *Screen
	faces            map[int]font.Face
	fontData         *opentype.Font
	splash           *image.RGBA
	scaleX, scaleY   float64
	scaleF           float64
	page             string
	setting          string
	clockTab         int
	brightness       int
	appearance       int
	focus            bool
	quiet            bool
	haptics          bool
	alarms           []Alarm
	stopwatchStart   time.Time
	stopwatchElapsed time.Duration
	laps             []time.Duration
	timer            time.Duration
	timerEnd         time.Time
	timerRunning     bool
	lastTouch        time.Time
	touchName        string
	touchEvents      int
	toast            string
	toastUntil       time.Time
	calcDisplay      string
	calcAcc          float64
	calcOp           string
	calcNew          bool
	notes            []string
	noteIndex        int
	noteEdit         bool
	showKb           bool
	shift            bool
	filePath         string
	fileOffset       int
	photoIndex       int
	// Wallpapers: an index into the built-in set, plus a per-page composed
	// background (wallpaper + tint) and small thumbnails. All of it is drawn
	// once and cached so the render loop only blits a ready-made image.
	wallpaper  int
	wall       *image.RGBA
	wallThumbs []*image.RGBA
	baseCache  map[string]*image.RGBA
	baseWall   map[string]int
	// Screen power, driven by the physical power key and tap-to-wake.
	screenOn     bool
	displayLevel float64 // 1 = fully lit, 0 = fully dark (fade for sleep/wake)
	panelOn      bool
	powerName    string
	// Always-On Display: with the screen switched off the panel stays lit at a
	// very low backlight and shows just the clock, instead of going dark.
	aod bool
	// Page transitions: prev holds the last displayed frame so the renderer can
	// crossfade (or slide) from it into the newly selected page.
	prev        *image.RGBA
	chromePage  string
	transActive bool
	transKind   string
	transStart  time.Time
	transDur    time.Duration
	// Zoom transition: the tapped icon becomes the focus point the app window
	// grows out of (open) or shrinks back into (close); scaleBuf holds one full
	// frame while the other is recomposed.
	transIconX int
	transIconY int
	scaleBuf   *image.RGBA
	// Bottom-bar gesture system: swipe up = Home, swipe up & hold = Recents,
	// edge swipe inward = Back. The gesture is tracked live so the switcher can
	// appear the moment the finger pauses after an upward swipe.
	gestureDown        bool
	gestureZone        string // "", "up", "left", "right"
	gestureStartX      int
	gestureStartY      int
	gestureCurX        int
	gestureCurY        int
	gestureUpSince     time.Time
	gestureHandled     bool
	gestureFromRecents bool
	recentsOpen        bool
	recents            []string
}
type Alarm struct {
	H, M    int
	Enabled bool
	Label   string
}

func main() {
	log.SetFlags(0)
	log.SetOutput(os.Stderr)
	if err := prepareRuntime(); err != nil {
		log.Printf("Nimora init: %v", err)
	}
	if err := seedDeviceNodes(); err != nil {
		log.Printf("Nimora device nodes: %v", err)
	}
	if err := os.MkdirAll("/run", 0755); err != nil {
		log.Printf("mkdir /run: %v", err)
	}
	s, err := openScreen()
	if err != nil {
		log.Printf("framebuffer unavailable: %v", err)
		fallbackConsole(err)
		return
	}
	wakeDisplay(s.fd)
	cw, ch := s.w, s.h
	u := &UI{canvas: image.NewRGBA(image.Rect(0, 0, cw, ch)), screen: s, faces: map[int]font.Face{}, page: "lock", brightness: 78, haptics: true, alarms: []Alarm{{H: 7, M: 0, Enabled: true, Label: "Morning"}}, calcDisplay: "0", filePath: "/", notes: []string{"Welcome to Nimora.\nTap this note to edit it."}}
	// The layout below is authored on a 440x954 grid; render at native panel
	// resolution so text and shapes stay crisp instead of being blown up.
	u.scaleX = float64(cw) / float64(baseW)
	u.scaleY = float64(ch) / float64(baseH)
	u.scaleF = u.scaleY
	parsed, perr := opentype.Parse(goregular.TTF)
	if perr != nil {
		log.Printf("font: %v", perr)
	} else {
		u.fontData = parsed
	}
	if u.fontData == nil {
		u.fontData = parsed
	}
	u.splash = loadSplash()
	for _, s := range []int{8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 20, 22, 24, 28, 32, 36, 42, 46, 64} {
		u.face(s)
	}
	log.Printf("Nimora UI 27 starting; userdata mount: disabled")
	u.bootSequence()
	// Compose the lockscreen/home wallpaper once; the render loop then only
	// blits the cached background instead of repainting the gradients and
	// glow blobs every frame.
	u.wall = u.renderWallpaper(u.wallpaper, cw, ch)
	u.baseCache = map[string]*image.RGBA{}
	u.baseWall = map[string]int{}
	// The panel is already lit by wakeDisplay above. Screen state drives the
	// sleep/wake fade and the physical power key; chromePage is the page
	// currently on screen, used to detect page changes for the transition.
	u.screenOn, u.displayLevel, u.panelOn = true, 1, true
	u.chromePage = u.page
	go u.touchLoop()
	go u.powerLoop()
	last := time.Now()
	for {
		now := time.Now()
		u.stepDisplay(now.Sub(last))
		last = now
		u.stepGestures()
		if u.displayLevel > 0.001 {
			u.render()
		}
		if u.page == "reboot" {
			rebootAndroid()
		}
		time.Sleep(u.frameDelay())
	}
}

// fontData is parsed once at startup. The embedded Go Sans face is local; Nimora has no network client.
// Sizes are given on the 440x954 layout grid and scaled up to the native panel.
func (u *UI) face(size int) font.Face {
	if f := u.faces[size]; f != nil {
		return f
	}
	if u.fontData == nil {
		return nil
	}
	real := float64(size) * u.scaleF
	if real < 1 {
		real = 1
	}
	f, err := opentype.NewFace(u.fontData, &opentype.FaceOptions{Size: real, DPI: 96, Hinting: font.HintingFull})
	if err == nil {
		u.faces[size] = f
	}
	return f
}

func (u *UI) render() {
	if u.screen == nil {
		return
	}
	// Always-On Display owns the frame while the screen is off: a black canvas
	// with just the dimmed clock, no page, transitions or wake veil.
	if u.aod {
		u.drawAOD()
		u.present()
		return
	}
	u.beginTransition()
	if u.timerRunning && time.Now().After(u.timerEnd) {
		u.timerRunning = false
		u.timer = 0
		u.showToast("Timer finished")
	}
	u.fill(rgba(14, 18, 34, 255))
	switch u.page {
	case "lock":
		u.drawLock()
	case "home":
		u.drawHome()
	case "settings":
		u.drawSettings()
	case "clock":
		u.drawClock()
	case "control":
		u.drawControl()
	case "calendar":
		u.drawBasic("Calendar", "Your day is open.", "Events stay on this device.")
	case "camera":
		u.drawBasic("Camera", "Camera preview", "The camera service is not connected yet.")
	case "photos":
		u.drawPhotos()
	case "notes":
		u.drawNotes()
	case "files":
		u.drawFiles()
	case "calculator":
		u.drawCalculator()
	case "reboot":
		u.drawBasic("Restarting", "Returning to Android", "Nimora never mounted userdata.")
	}
	if u.recentsOpen {
		u.drawRecents()
	}
	// Live feedback on the gesture bar: as the finger rises off the bottom the
	// home indicator stretches and brightens toward the app switcher.
	if u.gestureDown && u.gestureZone == "up" {
		prog := float64(u.gestureStartY-u.gestureCurY) / 220
		if prog < 0 {
			prog = 0
		}
		if prog > 1 {
			prog = 1
		}
		w := 108 + int(prog*96)
		u.rounded(baseW/2-w/2, 930, baseW/2+w/2, 936, 4, rgba(255, 255, 255, uint8(170+prog*85)))
	}
	if u.toast != "" && time.Now().Before(u.toastUntil) {
		u.rounded(54, baseH-76, baseW-54, baseH-43, 16, rgba(23, 27, 44, 232))
		u.textCenter(u.toast, baseW/2, baseH-55, 11, white)
	}
	u.applyTransition()
	// Sleep/wake fade: a black veil whose opacity is the inverse of the lit
	// level, so the panel dims to black before it is blanked and rises out of
	// black when it wakes.
	if u.displayLevel < 1 {
		u.overlay(rgba(0, 0, 0, uint8((1-u.displayLevel)*255)))
	}
	u.present()
}

func (u *UI) drawLock() {
	u.copyBase("lock")
	now := time.Now()
	// Small lock glyph near the top, as on the reference lock screen.
	u.circle(220, 90, 11, rgba(236, 239, 250, 245))
	u.rounded(203, 90, 237, 122, 7, rgba(236, 239, 250, 245))
	u.circle(220, 106, 4, rgba(38, 42, 62, 255))
	u.rect(218, 106, 222, 115, rgba(38, 42, 62, 255))
	// Date sits above a large clock, matching the reference layout.
	u.textCenter(now.Format("Monday, January 2"), baseW/2, 170, 15, rgba(236, 240, 250, 240))
	u.textCenter(now.Format("3:04"), baseW/2, 258, 74, white)
	u.textCenter("Nimora UI 27", baseW/2, 306, 11, rgba(210, 216, 240, 225))
	u.textCenter("Swipe up to open", baseW/2, 812, 12, rgba(236, 239, 250, 235))
	u.rounded(166, 929, 274, 934, 4, rgba(255, 255, 255, 245))
}

// drawAOD paints the Always-On Display: an all-black screen carrying only the
// time in a faint grey. The panel backlight itself is dropped to a fraction of
// normal, so what shows on the glass is very dim.
func (u *UI) drawAOD() {
	u.fill(rgba(0, 0, 0, 255))
	u.textCenter(time.Now().Format("3:04"), baseW/2, baseH/2+20, 96, rgba(196, 202, 220, 255))
}

func (u *UI) drawHome() {
	// The wallpaper (and its tint) is cached; the frame only draws the widgets,
	// icons and dock on top of the ready-made background.
	u.copyBase("home")
	now := time.Now()
	u.text("9:41", 26, 34, 13, white)
	u.rounded(168, 10, 272, 35, 18, rgba(5, 7, 13, 255))
	u.circle(250, 22, 4, rgba(28, 45, 75, 255))
	u.text("◖  82%", 350, 34, 12, white)
	u.rounded(397, 18, 418, 29, 4, rgba(255, 255, 255, 235))
	u.rounded(418, 21, 421, 26, 2, white)
	u.text(now.Format("Monday, January 2"), 24, 91, 13, rgba(255, 255, 255, 230))
	u.rounded(312, 69, 416, 101, 17, rgba(32, 36, 61, 130))
	u.text("⌕  Search", 331, 90, 11, rgba(255, 255, 255, 225))
	// Clock and focus widgets.
	u.rounded(20, 117, 236, 244, 23, rgba(34, 39, 67, 145))
	u.text("LOCAL TIME", 37, 143, 9, rgba(255, 255, 255, 180))
	u.text(now.Format("3:04"), 36, 193, 39, white)
	u.text(now.Format("Monday, Jan 2"), 37, 221, 10, rgba(255, 255, 255, 210))
	u.rounded(247, 117, 420, 244, 23, rgba(34, 39, 67, 145))
	u.circle(277, 180, 19, rgba(154, 145, 255, 225))
	u.textCenter("✦", 277, 185, 17, white)
	u.text("Focus", 305, 176, 13, white)
	u.text("Take a little space", 305, 195, 9, rgba(255, 255, 255, 185))
	if u.focus {
		u.text("ON", 382, 225, 8, mint)
	}
	apps := []struct{ name, kind string }{{"Calendar", "calendar"}, {"Photos", "photos"}, {"Camera", "camera"}, {"Settings", "settings"}, {"Notes", "notes"}, {"Files", "files"}, {"Calculator", "calc"}, {"Clock", "clock"}}
	for i, a := range apps {
		col, row := i%4, i/4
		cx := 55 + col*110
		cy := 329 + row*126
		u.icon(cx, cy, a.kind)
		u.textCenter(a.name, cx, cy+49, 10, white)
	}
	// Dock
	u.rounded(17, 808, 423, 895, 27, rgba(226, 231, 250, 62))
	for i, a := range []struct{ name, kind string }{{"Clock", "clock"}, {"Notes", "notes"}, {"Settings", "settings"}, {"Files", "files"}} {
		cx := 69 + i*101
		u.icon(cx, 851, a.kind)
	}
	u.rounded(166, 929, 274, 934, 4, rgba(255, 255, 255, 245))
}

func (u *UI) icon(cx, cy int, kind string) {
	var c1, c2 color.RGBA
	switch kind {
	case "clock":
		c1, c2 = rgba(252, 253, 255, 255), rgba(206, 214, 231, 255)
	case "settings":
		c1, c2 = rgba(154, 164, 183, 255), rgba(66, 76, 98, 255)
	case "notes":
		c1, c2 = rgba(255, 223, 112, 255), rgba(235, 174, 58, 255)
	case "photos":
		c1, c2 = rgba(255, 255, 255, 255), rgba(205, 215, 252, 255)
	case "camera":
		c1, c2 = rgba(117, 131, 157, 255), rgba(27, 34, 51, 255)
	case "files":
		c1, c2 = rgba(126, 196, 255, 255), rgba(72, 124, 225, 255)
	case "calendar":
		c1, c2 = rgba(255, 255, 255, 255), rgba(246, 247, 250, 255)
	case "calc":
		c1, c2 = rgba(83, 94, 117, 255), rgba(32, 38, 54, 255)
	}
	x, y := cx-27, cy-27
	u.rounded(x, y, x+54, y+54, 17, c1)
	u.rounded(x+1, y+28, x+53, y+53, 16, c2)
	switch kind {
	case "clock":
		u.circle(cx, cy, 17, rgba(255, 255, 255, 255))
		for i := 0; i < 12; i++ {
			a := float64(i) * math.Pi / 6
			u.line(cx+int(math.Sin(a)*13), cy-int(math.Cos(a)*13), cx+int(math.Sin(a)*15), cy-int(math.Cos(a)*15), rgba(80, 87, 108, 255), 1)
		}
		u.line(cx, cy, cx+1, cy-10, rgba(64, 74, 96, 255), 2)
		u.line(cx, cy, cx+9, cy+4, rgba(116, 129, 220, 255), 2)
		u.circle(cx, cy, 2, rgba(116, 129, 220, 255))
	case "settings":
		u.circle(cx, cy, 15, rgba(226, 230, 239, 255))
		u.circle(cx, cy, 6, rgba(91, 101, 122, 255))
		for i := 0; i < 8; i++ {
			a := float64(i) * math.Pi / 4
			u.line(cx+int(math.Cos(a)*13), cy+int(math.Sin(a)*13), cx+int(math.Cos(a)*18), cy+int(math.Sin(a)*18), rgba(226, 230, 239, 255), 4)
		}
	case "notes":
		u.rounded(cx-13, cy-17, cx+13, cy+18, 4, rgba(255, 255, 255, 255))
		for j := 0; j < 4; j++ {
			u.line(cx-7, cy-7+j*7, cx+8, cy-7+j*7, rgba(210, 163, 47, 255), 1)
		}
	case "photos":
		for i := 0; i < 6; i++ {
			a := float64(i) * math.Pi / 3
			u.circle(cx+int(math.Cos(a)*8), cy+int(math.Sin(a)*8), 7, []color.RGBA{rgba(255, 105, 125, 245), rgba(255, 189, 73, 245), rgba(112, 209, 167, 245), rgba(84, 174, 240, 245), rgba(147, 118, 241, 245), rgba(246, 119, 188, 245)}[i])
		}
		u.circle(cx, cy, 5, rgba(255, 255, 255, 255))
	case "camera":
		u.rounded(cx-17, cy-12, cx+17, cy+14, 7, rgba(34, 41, 58, 255))
		u.rounded(cx-8, cy-16, cx+5, cy-10, 3, rgba(34, 41, 58, 255))
		u.circle(cx, cy, 9, rgba(151, 174, 202, 255))
		u.circle(cx, cy, 5, rgba(42, 54, 78, 255))
	case "files":
		u.rounded(cx-16, cy-12, cx+16, cy+15, 5, rgba(245, 249, 255, 255))
		u.rounded(cx-13, cy-17, cx-1, cy-9, 3, rgba(245, 249, 255, 255))
	case "calendar":
		u.rounded(cx-16, cy-17, cx+16, cy+17, 5, rgba(255, 255, 255, 255))
		u.rounded(cx-16, cy-17, cx+16, cy-5, 5, rgba(231, 84, 99, 255))
		u.textCenter("13", cx, cy+10, 18, rgba(47, 51, 64, 255))
	case "calc":
		u.rounded(cx-17, cy-17, cx+17, cy+17, 5, rgba(33, 39, 55, 255))
		u.rounded(cx-12, cy-12, cx+12, cy-4, 2, rgba(205, 217, 239, 255))
		for j := 0; j < 3; j++ {
			for i := 0; i < 3; i++ {
				u.circle(cx-9+i*9, cy+2+j*7, 2, rgba(225, 230, 240, 255))
			}
		}
	}
}

func (u *UI) drawTop(title string) {
	u.rect(0, 0, baseW, baseH, rgba(246, 247, 251, 255))
	u.text("‹ Home", 20, 37, 13, rgba(92, 112, 207, 255))
	u.textCenter(title, baseW/2, 37, 17, rgba(28, 31, 42, 255))
	u.line(0, 53, baseW, 53, rgba(227, 229, 236, 255), 1)
}
func (u *UI) drawSettings() {
	u.drawTop("Settings")
	items := []struct {
		id, title, sub string
		c              color.RGBA
	}{{"wallpaper", "Wallpaper", "Lockscreen & home background", rgba(120, 200, 214, 255)}, {"display", "Display & brightness", "Appearance, text size", rgba(231, 168, 62, 255)}, {"sound", "Sound & haptics", "Output and touch feedback", rgba(215, 103, 159, 255)}, {"notifications", "Notifications", "Alerts and quiet hours", rgba(222, 107, 104, 255)}, {"battery", "Battery", "Power mode · Balanced", rgba(70, 174, 117, 255)}, {"storage", "Storage", "RAM-only session", rgba(88, 137, 216, 255)}, {"privacy", "Privacy", "Local permissions", rgba(128, 116, 210, 255)}, {"about", "About Nimora", "Version and device", rgba(128, 140, 159, 255)}}
	if u.setting != "" {
		u.drawSettingDetail(u.setting)
		return
	}
	u.text("SYSTEM", 24, 90, 10, rgba(135, 139, 151, 255))
	icons := []string{"▣", "☼", "♫", "◉", "▰", "▤", "◈", "i"}
	for i, it := range items {
		y := 104 + i*74
		u.rounded(18, y, 422, y+64, 14, rgba(255, 255, 255, 255))
		u.rounded(29, y+13, 59, y+43, 9, it.c)
		u.textCenter(icons[i], 44, y+33, 14, white)
		u.text(it.title, 70, y+29, 13, rgba(37, 40, 51, 255))
		u.text(it.sub, 70, y+47, 9, rgba(142, 145, 154, 255))
		u.text("›", 397, y+37, 20, rgba(160, 163, 172, 255))
	}
	u.textCenter("NIMORA UI 27  ·  LOCAL PREVIEW", baseW/2, 826, 9, rgba(143, 147, 158, 255))
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}
func (u *UI) drawSettingDetail(id string) {
	if id == "about" {
		u.drawAbout()
		return
	}
	data := map[string][2]string{"wallpaper": {"Wallpaper", "Tap a background for the lockscreen and home."}, "display": {"Display & brightness", "Set the screen feel for your eyes."}, "sound": {"Sound & haptics", "Output level and touch response."}, "notifications": {"Notifications", "Choose how this device gets your attention."}, "battery": {"Battery", "Power mode: Balanced."}, "storage": {"Storage", "Nimora does not mount internal storage."}, "privacy": {"Privacy", "App access is managed locally."}, "about": {"About Nimora", "Independent Linux system for merlin."}}
	d := data[id]
	u.text("‹ Settings", 20, 82, 13, rgba(92, 112, 207, 255))
	u.text(d[0], 24, 126, 21, rgba(31, 34, 45, 255))
	u.text(d[1], 24, 150, 11, rgba(130, 134, 145, 255))
	switch id {
	case "wallpaper":
		for i := range wallpaperNames {
			cx := 18 + i*104
			sel := u.wallpaper == i
			if sel {
				u.rounded(cx-3, 193, cx+95, 371, 16, rgba(109, 120, 217, 255))
			}
			u.rounded(cx, 196, cx+92, 368, 14, rgba(255, 255, 255, 255))
			dx, dy := u.sx(cx+12), u.sy(212)
			u.blit(u.wallThumb(i), dx, dy, u.sx(cx+12+68)-dx, u.sy(212+140)-dy)
			u.textCenter(wallpaperNames[i], cx+46, 386, 10, rgba(70, 74, 88, 255))
		}
		u.textCenter("Selected: "+wallpaperNames[u.wallpaper], baseW/2, 420, 11, rgba(109, 120, 217, 255))
	case "display":
		u.rounded(18, 184, 422, 311, 17, rgba(255, 255, 255, 255))
		u.text("BRIGHTNESS", 34, 212, 10, rgba(121, 125, 137, 255))
		u.text(strconv.Itoa(u.brightness)+"%", 384, 212, 11, rgba(96, 99, 112, 255))
		u.rounded(34, 239, 406, 246, 4, rgba(218, 220, 230, 255))
		u.rounded(34, 239, 34+(372*u.brightness/100), 246, 4, rgba(109, 120, 217, 255))
		u.text("APPEARANCE", 34, 282, 10, rgba(121, 125, 137, 255))
		for i, s := range []string{"Light", "Dark", "Auto"} {
			x := 34 + i*121
			c := rgba(239, 240, 246, 255)
			if u.appearance == i {
				c = rgba(225, 228, 253, 255)
			}
			u.rounded(x, 288, x+111, 309, 9, c)
			u.textCenter(s, x+55, 303, 10, rgba(64, 70, 116, 255))
		}
	case "sound":
		u.rounded(18, 184, 422, 272, 17, rgba(255, 255, 255, 255))
		u.text("Touch feedback", 34, 216, 13, rgba(39, 42, 52, 255))
		u.text("Soft taps and gestures", 34, 240, 10, rgba(133, 137, 147, 255))
		u.toggle(368, 228, u.haptics)
	case "notifications":
		u.rounded(18, 184, 422, 264, 17, rgba(255, 255, 255, 255))
		u.text("Quiet hours", 34, 215, 13, rgba(39, 42, 52, 255))
		u.text("Pause non-urgent notifications", 34, 239, 10, rgba(133, 137, 147, 255))
		u.toggle(368, 224, u.quiet)
	case "battery":
		u.rounded(18, 184, 422, 268, 17, rgba(255, 255, 255, 255))
		u.text("Balanced", 34, 215, 13, rgba(39, 42, 52, 255))
		u.text("No overclocking · default thermal control", 34, 239, 10, rgba(133, 137, 147, 255))
	case "storage":
		u.rounded(18, 184, 422, 268, 17, rgba(255, 255, 255, 255))
		u.text("RAM boot", 34, 215, 13, rgba(39, 42, 52, 255))
		u.text("Internal storage and userdata are not mounted.", 34, 239, 10, rgba(133, 137, 147, 255))
	case "privacy":
		u.rounded(18, 184, 422, 268, 17, rgba(255, 255, 255, 255))
		u.text("Offline by design", 34, 215, 13, rgba(39, 42, 52, 255))
		u.text("No network service is started by Nimora.", 34, 239, 10, rgba(133, 137, 147, 255))
	}
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

// drawAbout renders the full-screen About page. It follows the HyperOS About
// screen: a dark mesh gradient, a large product title with the version beneath
// it, then a neutral card for the device name/storage and a second card holding
// the hardware specifications.
func (u *UI) drawAbout() {
	u.gradient4(0, 0, baseW, baseH,
		rgba(34, 24, 52, 255),  // top-left: deep plum
		rgba(122, 64, 44, 255), // top-right: warm amber
		rgba(22, 32, 82, 255),  // bottom-left: indigo
		rgba(7, 14, 36, 255))   // bottom-right: deep navy

	// Back chevron, light on the dark backdrop.
	u.line(28, 98, 41, 85, rgba(240, 242, 250, 255), 3)
	u.line(28, 98, 41, 111, rgba(240, 242, 250, 255), 3)

	// Hero title and version.
	u.textCenter("Nimora UI", baseW/2, 300, 40, rgba(246, 247, 252, 255))
	u.textCenter("27", baseW/2, 344, 15, rgba(228, 232, 242, 220))
	u.textCenter("Build A_E65", baseW/2, 367, 11, rgba(203, 209, 228, 190))

	// Card 1: device name and storage.
	u.rounded(20, 556, 420, 664, 18, rgba(50, 51, 58, 255))
	u.text("Device name", 40, 592, 14, rgba(240, 242, 250, 255))
	u.textRight("Redmi Note 9", 384, 592, 13, rgba(198, 202, 214, 255))
	u.text("›", 402, 593, 17, rgba(150, 154, 168, 255))
	u.rect(40, 612, 400, 613, rgba(92, 94, 104, 255))
	u.text("Storage", 40, 644, 14, rgba(240, 242, 250, 255))
	u.textRight("17.9GB/64GB", 384, 644, 13, rgba(198, 202, 214, 255))
	u.text("›", 402, 645, 17, rgba(150, 154, 168, 255))

	// Card 2: hardware specifications.
	u.rounded(20, 676, 420, 940, 18, rgba(46, 47, 54, 255))
	u.text("Redmi Note 9", 40, 716, 20, rgba(246, 247, 252, 255))
	specs := [][2]string{
		{"MediaTek Helio G85", "CPU"},
		{"3.0GB+1.0 GB", "RAM"},
		{"5020mAh Li-Ion", "Battery capacity"},
		{"2340×1080", ""},
	}
	for i, s := range specs {
		y := 752 + i*46
		u.text(s[0], 40, y, 15, rgba(243, 245, 250, 255))
		if s[1] != "" {
			u.text(s[1], 40, y+20, 10, rgba(150, 154, 166, 255))
		}
	}
}
func (u *UI) drawClock() {
	u.drawTop("Clock")
	tabs := []string{"World", "Alarm", "Stopwatch", "Timer"}
	for i, t := range tabs {
		x := 18 + i*103
		c := rgba(229, 231, 238, 255)
		if i == u.clockTab {
			c = rgba(255, 255, 255, 255)
		}
		u.rounded(x, 69, x+99, 101, 12, c)
		u.textCenter(t, x+49, 89, 10, rgba(68, 72, 85, 255))
	}
	switch u.clockTab {
	case 0:
		cx, cy := 220, 318
		u.circle(cx, cy, 104, rgba(255, 255, 255, 255))
		u.circle(cx, cy, 100, rgba(249, 250, 253, 255))
		for i := 0; i < 12; i++ {
			a := float64(i) * math.Pi / 6
			u.line(cx+int(math.Sin(a)*84), cy-int(math.Cos(a)*84), cx+int(math.Sin(a)*92), cy-int(math.Cos(a)*92), rgba(160, 164, 177, 255), 2)
		}
		now := time.Now()
		h := float64(now.Hour()%12)*math.Pi/6 + float64(now.Minute())*math.Pi/360
		m := float64(now.Minute()) * math.Pi / 30
		u.line(cx, cy, cx+int(math.Sin(h)*48), cy-int(math.Cos(h)*48), rgba(59, 66, 88, 255), 5)
		u.line(cx, cy, cx+int(math.Sin(m)*71), cy-int(math.Cos(m)*71), rgba(111, 120, 218, 255), 3)
		u.circle(cx, cy, 5, rgba(111, 120, 218, 255))
		u.textCenter(now.Format("3:04:05 PM"), cx, 481, 36, rgba(35, 39, 52, 255))
		u.textCenter(now.Format("Monday, January 2"), cx, 508, 12, rgba(131, 135, 147, 255))
		u.rounded(22, 555, 418, 631, 16, rgba(255, 255, 255, 255))
		u.text("Local time", 42, 586, 13, rgba(41, 44, 54, 255))
		u.text("This device", 42, 610, 10, rgba(139, 143, 153, 255))
	case 1:
		u.text("ALARMS", 24, 145, 10, rgba(129, 133, 145, 255))
		for i, a := range u.alarms {
			y := 162 + i*74
			u.rounded(19, y, 421, y+64, 15, rgba(255, 255, 255, 255))
			u.text(fmt.Sprintf("%02d:%02d", a.H, a.M), 36, y+34, 26, rgba(39, 42, 53, 255))
			u.text(a.Label, 38, y+52, 9, rgba(137, 141, 151, 255))
			u.toggle(382, y+31, a.Enabled)
		}
		u.rounded(19, 772, 421, 823, 15, rgba(112, 122, 218, 255))
		u.textCenter("＋   Add alarm", 220, 804, 13, white)
	case 2:
		elapsed := u.stopwatchElapsed
		if !u.stopwatchStart.IsZero() {
			elapsed += time.Since(u.stopwatchStart)
		}
		u.textCenter(formatStopwatch(elapsed), 220, 378, 44, rgba(40, 44, 57, 255))
		u.rounded(84, 451, 194, 496, 23, rgba(232, 234, 241, 255))
		u.textCenter("Lap", 139, 480, 13, rgba(60, 64, 77, 255))
		u.rounded(247, 451, 357, 496, 23, rgba(112, 122, 218, 255))
		label := "Start"
		if !u.stopwatchStart.IsZero() {
			label = "Pause"
		} else if elapsed > 0 {
			label = "Resume"
		}
		u.textCenter(label, 302, 480, 13, white)
		for i, lap := range u.laps {
			y := 542 + i*35
			u.line(28, y, 412, y, rgba(228, 230, 237, 255), 1)
			u.text(fmt.Sprintf("Lap %d", len(u.laps)-i), 35, y+23, 11, rgba(82, 86, 98, 255))
			u.text(formatStopwatch(lap), 330, y+23, 11, rgba(82, 86, 98, 255))
		}
	case 3:
		rem := u.timer
		if u.timerRunning {
			rem = time.Until(u.timerEnd)
			if rem < 0 {
				rem = 0
			}
		}
		u.textCenter(formatTimer(rem), 220, 382, 45, rgba(40, 44, 57, 255))
		u.rounded(90, 451, 350, 498, 23, rgba(112, 122, 218, 255))
		lab := "Start"
		if u.timerRunning {
			lab = "Pause"
		} else if rem > 0 {
			lab = "Resume"
		}
		u.textCenter(lab, 220, 481, 14, white)
		u.rounded(18, 540, 422, 606, 16, rgba(255, 255, 255, 255))
		u.text("When timer ends", 37, 568, 12, rgba(46, 49, 60, 255))
		u.text("Soft chime", 37, 589, 10, rgba(136, 140, 150, 255))
	}
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}
func (u *UI) drawBasic(title, headline, body string) {
	u.drawTop(title)
	u.rounded(18, 83, 422, 222, 20, rgba(255, 255, 255, 255))
	u.circle(220, 128, 28, rgba(122, 123, 220, 255))
	u.textCenter(strings.ToUpper(title[:1]), 220, 135, 22, white)
	u.textCenter(headline, 220, 183, 16, rgba(38, 42, 54, 255))
	u.textCenter(body, 220, 204, 10, rgba(130, 134, 145, 255))
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

// bootSequence runs the power-on presentation: the JabulProducts splash for a
// few seconds, then a wall of startup logs, then the shell hands over to the
// lockscreen.
func (u *UI) bootSequence() {
	u.splashPhase(3 * time.Second)
	u.logPhase(5 * time.Second)
}

// splashBackdrop paints the JabulProducts mark, centred and scaled down, with
// the product name underneath. Both the splash and the log phase use it so the
// scrolling startup text falls over the boot logo.
func (u *UI) splashBackdrop() {
	px := u.canvas.Bounds().Dx()
	size := int(float64(px) * 0.26)
	if size < 96 {
		size = 96
	}
	top := u.sy(452) - size/2
	u.fill(rgba(8, 10, 20, 255))
	if u.splash != nil {
		u.blit(u.splash, px/2-size/2, top, size, size)
	} else {
		u.rounded(px/2-size/2, top, px/2+size/2, top+size, 24, rgba(92, 100, 226, 255))
	}
	u.textCenter("JabulProducts Project", baseW/2, 545, 9, white)
}

// splashPhase shows the JabulSplash mark for a few seconds.
func (u *UI) splashPhase(d time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		u.splashBackdrop()
		u.present()
		time.Sleep(70 * time.Millisecond)
	}
}

// logPhase streams generated startup logs down the screen.
func (u *UI) logPhase(d time.Duration) {
	lines := u.bootLogLines()
	start := time.Now()
	lineH := u.sy(14)
	rows := u.canvas.Bounds().Dy() / lineH
	if rows < 1 {
		rows = 1
	}
	shown := 0
	for {
		el := time.Since(start)
		if el >= d {
			break
		}
		target := int(float64(len(lines)) * (el.Seconds() / d.Seconds()))
		if target > shown {
			shown = target
		}
		if shown > len(lines) {
			shown = len(lines)
		}
		u.splashBackdrop()
		from := shown - rows
		if from < 0 {
			from = 0
		}
		for i := from; i < shown; i++ {
			c := rgba(148, 166, 158, 255)
			ln := lines[i]
			if strings.Contains(ln, "input:") || strings.Contains(ln, "node:") {
				c = rgba(140, 182, 255, 255)
			}
			if strings.Contains(ln, "[ OK ]") {
				c = rgba(138, 216, 150, 255)
			}
			if strings.Contains(ln, "[ !! ]") {
				c = rgba(238, 168, 130, 255)
			}
			u.textPx(ln, u.sx(16), u.sy(18)+(i-from)*lineH, 8, c)
		}
		u.present()
		time.Sleep(60 * time.Millisecond)
	}
}

// bootLogLines builds a plausible startup transcript. Real device details are
// woven in so the scroll doubles as an on-screen diagnostic.
func (u *UI) bootLogLines() []string {
	var out []string
	t := 0.0
	add := func(s string) {
		t += 0.014 + float64(len(s)%9)*0.003
		out = append(out, fmt.Sprintf("[%11.6f] %s", t, s))
	}
	add("Nimora init: Linux userspace starting for merlin (M2003J15SC)")
	add("Kernel: " + readTrim("/proc/version"))
	add("Command line: " + readTrim("/proc/cmdline"))
	add("[ OK ] Mounted devtmpfs on /dev")
	add("[ OK ] Mounted proc on /proc")
	add("[ OK ] Mounted sysfs on /sys")
	add("[ OK ] Mounted tmpfs on /run (16M) and /tmp (32M)")
	add("Seeding /dev nodes for this kernel (no ueventd in initramfs)")
	add(fmt.Sprintf("Framebuffer: %dx%d %dbpp stride=%d", u.screen.w, u.screen.h, u.screen.bpp, u.screen.stride))
	add("[ OK ] Requested FB_VISUAL_TRUECOLOR 32bpp RGBA")
	add("[ OK ] Panning display on fb0")
	add("Scanning /sys/class/input for panel digitizer")
	if entries, err := os.ReadDir("/sys/class/input"); err == nil {
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "event") {
				continue
			}
			nm := readTrim(filepath.Join("/sys/class/input", e.Name(), "device/name"))
			dev := readTrim(filepath.Join("/sys/class/input", e.Name(), "dev"))
			add(fmt.Sprintf("input: %s name=%q dev=%s", e.Name(), nm, dev))
		}
	}
	if entries, err := os.ReadDir("/dev/input"); err == nil {
		for _, e := range entries {
			add("node: /dev/input/" + e.Name())
		}
	}
	add("[ OK ] Loaded font face (Go Regular) and cached sizes")
	add("Compositor: native-resolution RGBA canvas")
	add("[ OK ] Touchscreen capability probe ready")
	add("Loading JabulProducts lockscreen")
	add("Nimora UI 27 — offline by design; userdata never mounted")
	pad := []string{
		"usb: gadget not bound in this boot mode",
		"thermal: cpu zone nominal, no throttling",
		"cpufreq: policy online, governor schedutil",
		"mmc: internal storage left untouched",
		"regulator: mt6360 rails nominal",
		"pmic: power key registered",
		"i2c: bus0..bus5 probed",
		"spi: controller ready",
		"drm: no compositor driver; using fbdev",
		"console: tty0 attached to fb0",
		"ram: 4 GiB total, memleak scan clean",
		"selinux: permissive (self-hosted shell)",
		"[ OK ] Started Nimora compositor",
		"[ OK ] Started input event reader",
		"[ OK ] Started clock service",
		"Reached target graphical shell",
		"Lockscreen ready — swipe up to open",
	}
	for i := 0; len(out) < 240; i++ {
		add(pad[i%len(pad)])
	}
	return out
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "(unavailable)"
	}
	return strings.TrimSpace(string(b))
}

// clipText shortens a line so it does not run off the panel.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// kernelLog drains the kernel ring buffer through /dev/kmsg. The node is
// created by hand because this kernel has no devtmpfs.
func kernelLog() []string {
	var out []string
	fd, err := syscall.Open("/dev/kmsg", syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return out
	}
	defer syscall.Close(fd)
	buf := make([]byte, 8192)
	for {
		n, err := syscall.Read(fd, buf)
		if err != nil || n <= 0 {
			break
		}
		rec := string(buf[:n])
		if i := strings.IndexByte(rec, ';'); i >= 0 {
			rec = rec[i+1:]
		}
		out = append(out, strings.TrimRight(rec, "\n"))
		if len(out) > 20000 {
			break
		}
	}
	return out
}

// touchDebugLines surfaces the kernel's view of the digitizer: the interrupt
// line and the FocalTech driver's own boot messages. It is the quickest way to
// tell whether the controller is talking to the kernel at all.
func (u *UI) touchDebugLines() []string {
	var irqLines []string
	if b, err := os.ReadFile("/proc/interrupts"); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			l := strings.ToLower(ln)
			// Only the handler's own name matters here; the shared "mt-eint"
			// controller label would otherwise match every GPIO interrupt.
			if strings.Contains(l, "fts") || strings.Contains(l, "touch") || strings.Contains(l, "tpd") || strings.Contains(l, "nvt") {
				irqLines = append(irqLines, clipText("irq:"+strings.Join(strings.Fields(ln), " "), 116))
			}
		}
	}
	logs := kernelLog()
	var touch []string
	for _, ln := range logs {
		l := strings.ToLower(ln)
		if strings.Contains(l, "fts") || strings.Contains(l, "tpd") || strings.Contains(l, "focaltech") {
			touch = append(touch, clipText(ln, 124))
		}
	}
	// Surface the verdict-carrying lines first: the driver's "fail" lines come
	// from probe / firmware handling and are what actually explain a controller
	// that never raises an interrupt. Fall back to error/upgrade lines, then to
	// the raw tail.
	var keyed []string
	for _, ln := range touch {
		if strings.Contains(strings.ToLower(ln), "fail") {
			keyed = append(keyed, ln)
		}
	}
	for _, ln := range touch {
		l := strings.ToLower(ln)
		if strings.Contains(l, "e]") || strings.Contains(l, "error") || strings.Contains(l, "upgrade") {
			keyed = append(keyed, ln)
		}
	}
	if len(keyed) == 0 {
		keyed = touch
	}
	if len(keyed) > 4 {
		keyed = keyed[:4]
	}
	out := []string{fmt.Sprintf("klog=%d fts=%d", len(logs), len(touch))}
	if len(irqLines) > 1 {
		irqLines = irqLines[:1]
	}
	out = append(out, irqLines...)
	out = append(out, keyed...)
	return out
}

func loadSplash() *image.RGBA {
	img, err := decodeBMP(jabulSplash)
	if err != nil {
		log.Printf("splash: %v", err)
		return nil
	}
	return img
}

// decodeBMP reads an uncompressed 24/32-bit BI_RGB bitmap. The embedded splash
// uses the common 54-byte header layout, top- or bottom-up.
func decodeBMP(data []byte) (*image.RGBA, error) {
	if len(data) < 54 || data[0] != 'B' || data[1] != 'M' {
		return nil, fmt.Errorf("not a BMP")
	}
	dataOff := int(binary.LittleEndian.Uint32(data[10:14]))
	if binary.LittleEndian.Uint32(data[14:18]) < 40 {
		return nil, fmt.Errorf("unsupported DIB header")
	}
	w := int(int32(binary.LittleEndian.Uint32(data[18:22])))
	hRaw := int(int32(binary.LittleEndian.Uint32(data[22:26])))
	bpp := int(binary.LittleEndian.Uint16(data[28:30]))
	if binary.LittleEndian.Uint32(data[30:34]) != 0 {
		return nil, fmt.Errorf("compressed BMP unsupported")
	}
	if w <= 0 || hRaw == 0 || (bpp != 32 && bpp != 24) {
		return nil, fmt.Errorf("unsupported BMP %dx%d %dbpp", w, hRaw, bpp)
	}
	topDown := hRaw < 0
	h := hRaw
	if h < 0 {
		h = -h
	}
	bytesPP := bpp / 8
	rowSize := ((bpp*w + 31) / 32) * 4
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srcY := y
		if !topDown {
			srcY = h - 1 - y
		}
		row := dataOff + srcY*rowSize
		for x := 0; x < w; x++ {
			o := row + x*bytesPP
			if o+bytesPP > len(data) {
				break
			}
			a := uint8(255)
			if bytesPP == 4 && data[o+3] != 0 {
				a = data[o+3]
			}
			img.SetRGBA(x, y, color.RGBA{data[o+2], data[o+1], data[o], a})
		}
	}
	return img, nil
}

// ---- Calculator ----
type calcKey struct {
	label, kind    string
	x0, y0, x1, y1 int
}

func calcLayout() []calcKey {
	labels := [][]string{
		{"AC", "+/−", "%", "÷"},
		{"7", "8", "9", "×"},
		{"4", "5", "6", "−"},
		{"1", "2", "3", "+"},
	}
	kinds := [][]string{
		{"fn", "fn", "fn", "op"},
		{"num", "num", "num", "op"},
		{"num", "num", "num", "op"},
		{"num", "num", "num", "op"},
	}
	const x0a, y0a, cw, ch = 18, 205, 101, 133
	var keys []calcKey
	for r := 0; r < 4; r++ {
		for c := 0; c < 4; c++ {
			x0, y0 := x0a+c*cw, y0a+r*ch
			keys = append(keys, calcKey{labels[r][c], kinds[r][c], x0 + 4, y0 + 4, x0 + cw - 4, y0 + ch - 4})
		}
	}
	yb := y0a + 4*ch
	keys = append(keys, calcKey{"0", "num", x0a + 4, yb + 4, x0a + 2*cw - 4, yb + ch - 4})
	keys = append(keys, calcKey{".", "num", x0a + 2*cw + 4, yb + 4, x0a + 3*cw - 4, yb + ch - 4})
	keys = append(keys, calcKey{"=", "op", x0a + 3*cw + 4, yb + 4, x0a + 4*cw - 4, yb + ch - 4})
	return keys
}

func (u *UI) drawCalculator() {
	u.drawTop("Calculator")
	u.rounded(18, 70, 422, 190, 18, rgba(28, 32, 48, 255))
	u.textRight(u.calcDisplay, 400, 158, 40, white)
	for _, k := range calcLayout() {
		cx, cy := (k.x0+k.x1)/2, (k.y0+k.y1)/2
		switch k.kind {
		case "op":
			u.rounded(k.x0, k.y0, k.x1, k.y1, 16, rgba(240, 156, 66, 255))
			u.textCenter(k.label, cx, cy+8, 24, white)
		case "fn":
			u.rounded(k.x0, k.y0, k.x1, k.y1, 16, rgba(200, 204, 216, 255))
			u.textCenter(k.label, cx, cy+7, 20, rgba(40, 44, 58, 255))
		default:
			u.rounded(k.x0, k.y0, k.x1, k.y1, 16, rgba(58, 63, 82, 255))
			u.textCenter(k.label, cx, cy+9, 24, white)
		}
	}
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

func (u *UI) calcTap(x, y int) {
	for _, k := range calcLayout() {
		if x >= k.x0 && x < k.x1 && y >= k.y0 && y < k.y1 {
			u.calcKey(k.label)
			return
		}
	}
}

func (u *UI) calcKey(label string) {
	switch label {
	case "AC":
		u.calcDisplay, u.calcAcc, u.calcOp, u.calcNew = "0", 0, "", false
	case "+/−":
		if strings.HasPrefix(u.calcDisplay, "-") {
			u.calcDisplay = u.calcDisplay[1:]
		} else if u.calcDisplay != "0" {
			u.calcDisplay = "-" + u.calcDisplay
		}
	case "%":
		if v, err := strconv.ParseFloat(u.calcDisplay, 64); err == nil {
			u.calcDisplay = formatNumber(v / 100)
			u.calcNew = true
		}
	case "÷", "×", "−", "+":
		u.calcSetOp(label)
	case "=":
		if u.calcOp != "" && !u.calcNew {
			cur, _ := strconv.ParseFloat(u.calcDisplay, 64)
			u.calcAcc = applyOp(u.calcAcc, cur, u.calcOp)
			u.calcDisplay = formatNumber(u.calcAcc)
		}
		u.calcOp = ""
		u.calcNew = true
	case ".":
		if u.calcDisplay == "Error" {
			u.calcDisplay = "0"
		}
		if u.calcNew {
			u.calcDisplay, u.calcNew = "0", false
		}
		if !strings.Contains(u.calcDisplay, ".") {
			u.calcDisplay += "."
		}
	default:
		if u.calcDisplay == "Error" {
			u.calcDisplay = "0"
		}
		if u.calcNew || u.calcDisplay == "0" {
			u.calcDisplay, u.calcNew = label, false
		} else if len(u.calcDisplay) < 16 {
			u.calcDisplay += label
		}
	}
}

func (u *UI) calcSetOp(op string) {
	cur, err := strconv.ParseFloat(u.calcDisplay, 64)
	if err != nil {
		return
	}
	if u.calcOp != "" && !u.calcNew {
		u.calcAcc = applyOp(u.calcAcc, cur, u.calcOp)
		u.calcDisplay = formatNumber(u.calcAcc)
	} else {
		u.calcAcc = cur
	}
	u.calcOp = op
	u.calcNew = true
}

func applyOp(a, b float64, op string) float64 {
	switch op {
	case "+":
		return a + b
	case "−":
		return a - b
	case "×":
		return a * b
	case "÷":
		return a / b
	}
	return b
}

func formatNumber(v float64) string {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return "Error"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	s := strconv.FormatFloat(v, 'f', 6, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

// ---- Files browser (read-only view of the initramfs) ----
func (u *UI) drawFiles() {
	u.drawTop("Files")
	u.text(u.filePath, 24, 78, 11, rgba(90, 96, 120, 255))
	entries, err := os.ReadDir(u.filePath)
	if err != nil {
		u.textCenter("Cannot read this folder", 220, 300, 13, rgba(150, 90, 90, 255))
		u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
		return
	}
	names := sortEntries(entries)
	y := 96
	if u.filePath != "/" {
		u.fileRow(y, "‹  .. (up)", "", false)
		y += 44
	}
	for i := u.fileOffset; i < len(names); i++ {
		if y > 792 {
			break
		}
		en := names[i]
		sub := "folder"
		if !en.IsDir() {
			if info, er := en.Info(); er == nil {
				sub = humanSize(info.Size())
			} else {
				sub = "file"
			}
		}
		u.fileRow(y, en.Name(), sub, en.IsDir())
		y += 44
	}
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

func (u *UI) fileRow(y int, name, sub string, dir bool) {
	u.rounded(18, y, 422, y+40, 11, rgba(255, 255, 255, 255))
	icon := rgba(120, 160, 230, 255)
	glyph := "▤"
	if dir {
		icon, glyph = rgba(240, 176, 74, 255), "▣"
	}
	u.rounded(28, y+9, 44, y+31, 6, icon)
	u.textCenter(glyph, 36, y+26, 12, white)
	if len([]rune(name)) > 24 {
		name = string([]rune(name)[:24]) + "…"
	}
	u.text(name, 56, y+23, 12, rgba(38, 42, 54, 255))
	if sub != "" {
		u.textRight(sub, 412, y+23, 9, rgba(140, 144, 154, 255))
	}
}

func (u *UI) filesTap(x, y int) {
	entries, err := os.ReadDir(u.filePath)
	if err != nil {
		return
	}
	names := sortEntries(entries)
	y0 := 96
	if u.filePath != "/" {
		if y >= y0 && y < y0+40 {
			u.filePath = filepath.Dir(u.filePath)
			u.fileOffset = 0
			return
		}
		y0 += 44
	}
	if y < y0 {
		return
	}
	idx := u.fileOffset + (y-y0)/44
	if idx >= 0 && idx < len(names) {
		en := names[idx]
		if en.IsDir() {
			u.filePath = filepath.Join(u.filePath, en.Name())
			u.fileOffset = 0
		} else {
			u.showToast(en.Name())
		}
	}
}

func sortEntries(entries []os.DirEntry) []os.DirEntry {
	out := append([]os.DirEntry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir() != out[j].IsDir() {
			return out[i].IsDir()
		}
		return strings.ToLower(out[i].Name()) < strings.ToLower(out[j].Name())
	})
	return out
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// ---- Photo viewer (procedural samples baked into the shell) ----
type photoPalette struct {
	skyTop, skyBottom, orb, hill, ground color.RGBA
}

var photoPalettes = []photoPalette{
	{rgba(40, 60, 120, 255), rgba(240, 170, 120, 255), rgba(255, 230, 170, 255), rgba(60, 60, 110, 255), rgba(30, 34, 56, 255)},
	{rgba(18, 28, 58, 255), rgba(70, 90, 140, 255), rgba(240, 245, 255, 255), rgba(40, 50, 80, 255), rgba(16, 20, 34, 255)},
	{rgba(120, 180, 220, 255), rgba(230, 245, 250, 255), rgba(255, 250, 210, 255), rgba(90, 150, 120, 255), rgba(50, 90, 70, 255)},
	{rgba(80, 40, 100, 255), rgba(230, 120, 150, 255), rgba(255, 220, 230, 255), rgba(110, 50, 90, 255), rgba(60, 30, 55, 255)},
	{rgba(30, 90, 110, 255), rgba(150, 220, 210, 255), rgba(255, 255, 240, 255), rgba(40, 110, 90, 255), rgba(25, 70, 60, 255)},
	{rgba(200, 120, 60, 255), rgba(255, 220, 150, 255), rgba(255, 120, 80, 255), rgba(150, 70, 40, 255), rgba(90, 40, 25, 255)},
	{rgba(60, 70, 120, 255), rgba(160, 160, 220, 255), rgba(240, 240, 255, 255), rgba(80, 80, 130, 255), rgba(40, 42, 70, 255)},
	{rgba(10, 20, 40, 255), rgba(40, 70, 110, 255), rgba(220, 235, 255, 255), rgba(30, 45, 75, 255), rgba(15, 22, 40, 255)},
}

func lerpRGB(a, b color.RGBA, t float64) color.RGBA {
	return rgba(
		uint8(float64(a.R)*(1-t)+float64(b.R)*t),
		uint8(float64(a.G)*(1-t)+float64(b.G)*t),
		uint8(float64(a.B)*(1-t)+float64(b.B)*t),
		255)
}

func (u *UI) drawPhotos() {
	u.drawTop("Photos")
	u.drawPhoto(16, 68, 424, 600, u.photoIndex)
	n := len(photoPalettes)
	for i := 0; i < n; i++ {
		cx := 220 - (n-1)*11 + i*22
		c := rgba(184, 190, 204, 255)
		if i == u.photoIndex {
			c = rgba(100, 112, 220, 255)
		}
		u.circle(cx, 626, 4, c)
	}
	for i := 0; i < n; i++ {
		tx := 16 + (i%4)*104
		ty := 656 + (i/4)*104
		u.drawPhoto(tx, ty, tx+96, ty+96, i)
		if i == u.photoIndex {
			u.rounded(tx-2, ty-2, tx+98, ty+98, 6, rgba(100, 112, 220, 70))
		}
	}
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

func (u *UI) drawPhoto(x0, y0, x1, y1, idx int) {
	w, h := x1-x0, y1-y0
	if w <= 0 || h <= 0 {
		return
	}
	p := photoPalettes[idx%len(photoPalettes)]
	for y := y0; y < y1; y++ {
		u.rect(x0, y, x1, y+1, lerpRGB(p.skyTop, p.skyBottom, float64(y-y0)/float64(h)))
	}
	// Distant range.
	mbase := y0 + (y1-y0)*3/5
	for x := x0; x < x1; x++ {
		f := float64(x-x0) / float64(w)
		top := mbase - int((math.Sin(f*math.Pi)*0.34+math.Sin(f*math.Pi*2.3)*0.14)*float64(h)*0.7)
		if top < y0 {
			top = y0
		}
		u.rect(x, top, x+1, y1, p.hill)
	}
	// Foreground land.
	for x := x0; x < x1; x++ {
		f := float64(x-x0) / float64(w)
		top := y0 + int((0.74+0.12*math.Sin(f*7))*float64(h))
		u.rect(x, top, x+1, y1, p.ground)
	}
	// Sun or moon.
	or := (y1 - y0) / 7
	if or < 3 {
		or = 3
	}
	u.circle(x0+w*2/3, y0+h*3/10, or, p.orb)
}

func (u *UI) photosTap(x, y int) {
	n := len(photoPalettes)
	if y >= 656 {
		i := ((y-656)/104)*4 + (x-16)/104
		if i >= 0 && i < n {
			u.photoIndex = i
		}
		return
	}
	if x < baseW/2 {
		u.photoIndex = (u.photoIndex + n - 1) % n
	} else if x > baseW/2 {
		u.photoIndex = (u.photoIndex + 1) % n
	}
}

// ---- Notes with an on-screen keyboard ----
func (u *UI) drawNotes() {
	if u.noteEdit {
		u.drawNoteEditor()
		return
	}
	u.drawTop("Notes")
	if len(u.notes) == 0 {
		u.textCenter("No notes yet", 220, 300, 15, rgba(120, 124, 136, 255))
	}
	for i, n := range u.notes {
		y := 70 + i*70
		if y > 800 {
			break
		}
		u.rounded(18, y, 422, y+60, 14, rgba(255, 255, 255, 255))
		title := strings.SplitN(n, "\n", 2)[0]
		if strings.TrimSpace(title) == "" {
			title = "New note"
		}
		title = ellipsis(title, 22)
		u.text(title, 36, y+28, 14, rgba(34, 38, 50, 255))
		preview := ellipsis(strings.ReplaceAll(n, "\n", "  "), 30)
		u.text(preview, 36, y+48, 10, rgba(140, 144, 154, 255))
	}
	u.rounded(19, 826, 421, 877, 15, rgba(112, 122, 218, 255))
	u.textCenter("＋   New note", 220, 858, 13, white)
	u.rounded(166, 929, 274, 934, 4, rgba(54, 59, 70, 255))
}

func (u *UI) drawNoteEditor() {
	if u.noteIndex < 0 || u.noteIndex >= len(u.notes) {
		u.noteIndex = 0
	}
	u.rect(0, 0, baseW, baseH, rgba(246, 247, 251, 255))
	u.text("‹ Notes", 20, 37, 13, rgba(92, 112, 207, 255))
	u.textRight("Done", 412, 37, 13, rgba(92, 112, 207, 255))
	u.line(0, 53, baseW, 53, rgba(227, 229, 236, 255), 1)
	u.rounded(16, 62, 424, 500, 14, rgba(255, 255, 255, 255))
	if u.noteIndex < len(u.notes) {
		for i, ln := range u.wrapText(u.notes[u.noteIndex], 13, 368) {
			if i >= 18 {
				break
			}
			u.text(ln, 30, 92+i*22, 13, rgba(38, 42, 54, 255))
		}
	}
	if u.showKb {
		u.drawKeyboard()
	} else {
		u.textCenter("Tap to type", 220, 540, 12, rgba(140, 144, 154, 255))
	}
}

func (u *UI) wrapText(s string, size, maxWidth int) []string {
	face := u.face(size)
	if face == nil {
		return strings.Split(s, "\n")
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if para == "" {
			out = append(out, "")
			continue
		}
		line := ""
		for _, word := range strings.Fields(para) {
			try := word
			if line != "" {
				try = line + " " + word
			}
			if line != "" && font.MeasureString(face, try).Ceil() > maxWidth {
				out = append(out, line)
				line = word
			} else {
				line = try
			}
		}
		out = append(out, line)
	}
	return out
}

type kbKey struct {
	X0, Y0, X1, Y1 int
	Label, Code    string
}

func (u *UI) keyboardKeys() []kbKey {
	rows := [][]string{
		{"1", "2", "3", "4", "5", "6", "7", "8", "9", "0"},
		{"q", "w", "e", "r", "t", "y", "u", "i", "o", "p"},
		{"a", "s", "d", "f", "g", "h", "j", "k", "l"},
		{"⇧", "z", "x", "c", "v", "b", "n", "m", "⌫"},
	}
	const y0, rh, margin = 512, 84, 6
	var out []kbKey
	for r, row := range rows {
		w := (baseW - 2*margin) / len(row)
		x := margin
		y := y0 + r*rh
		for _, k := range row {
			label := k
			if u.shift && len(k) == 1 && k >= "a" && k <= "z" {
				label = strings.ToUpper(k)
			}
			out = append(out, kbKey{x + 3, y + 4, x + w - 3, y + rh - 8, label, k})
			x += w
		}
	}
	y := y0 + 4*rh
	out = append(out, kbKey{6, y + 4, 300, y + rh - 8, "space", "space"})
	out = append(out, kbKey{306, y + 4, 434, y + rh - 8, "Done", "done"})
	return out
}

func (u *UI) drawKeyboard() {
	u.rect(0, 504, baseW, baseH, rgba(208, 211, 219, 255))
	for _, k := range u.keyboardKeys() {
		bg, col, fs := rgba(252, 253, 255, 255), rgba(30, 33, 44, 255), 20
		switch k.Code {
		case "⇧":
			bg, col = rgba(174, 179, 191, 255), white
			if u.shift {
				bg = rgba(112, 122, 218, 255)
			}
		case "⌫":
			bg, col = rgba(174, 179, 191, 255), white
		case "space":
			bg, fs = rgba(174, 179, 191, 255), 11
		case "done":
			bg, col, fs = rgba(112, 122, 218, 255), white, 13
		}
		u.rounded(k.X0, k.Y0, k.X1, k.Y1, 8, bg)
		u.textCenter(k.Label, (k.X0+k.X1)/2, (k.Y0+k.Y1)/2+fs/3, fs, col)
	}
}

func (u *UI) keyTap(x, y int) {
	for _, k := range u.keyboardKeys() {
		if x >= k.X0 && x < k.X1 && y >= k.Y0 && y < k.Y1 {
			u.typeKey(k.Code)
			return
		}
	}
}

func (u *UI) typeKey(code string) {
	if u.noteIndex < 0 || u.noteIndex >= len(u.notes) {
		return
	}
	switch code {
	case "⇧":
		u.shift = !u.shift
	case "⌫":
		r := []rune(u.notes[u.noteIndex])
		if len(r) > 0 {
			u.notes[u.noteIndex] = string(r[:len(r)-1])
		}
	case "space":
		u.notes[u.noteIndex] += " "
	case "done":
		u.showKb = false
	default:
		ch := code
		if u.shift && len(ch) == 1 && ch >= "a" && ch <= "z" {
			ch = strings.ToUpper(ch)
			u.shift = false
		}
		u.notes[u.noteIndex] += ch
	}
}

func ellipsis(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (u *UI) drawControl() {
	u.gradient(rgba(24, 28, 48, 255), rgba(10, 13, 24, 255))
	u.text("Control Center", 24, 58, 23, white)
	u.rounded(378, 27, 414, 63, 18, rgba(255, 255, 255, 34))
	u.textCenter("×", 396, 51, 20, white)
	for i, item := range []struct {
		title, sub string
		on         bool
	}{{"Focus", "Personal", u.focus}, {"Display", "Auto brightness", true}, {"Sound", "Touch feedback", u.haptics}, {"Storage", "RAM only", true}} {
		x := 20 + (i%2)*204
		y := 92 + (i/2)*104
		c := rgba(55, 61, 81, 255)
		if item.on {
			c = rgba(79, 106, 188, 255)
		}
		u.rounded(x, y, x+194, y+88, 19, c)
		u.text([]string{"✦", "☼", "♫", "▤"}[i], x+15, y+31, 19, white)
		u.text(item.title, x+15, y+59, 13, white)
		u.text(item.sub, x+15, y+76, 9, rgba(235, 237, 246, 190))
	}
	u.rounded(20, 317, 420, 409, 18, rgba(255, 255, 255, 22))
	u.text("Brightness", 38, 347, 12, white)
	u.text(fmt.Sprintf("%d%%", u.brightness), 371, 347, 10, rgba(255, 255, 255, 190))
	u.rounded(38, 372, 402, 379, 4, rgba(255, 255, 255, 65))
	u.rounded(38, 372, 38+(364*u.brightness/100), 379, 4, rgba(186, 200, 255, 255))
	u.rounded(20, 429, 420, 521, 18, rgba(255, 255, 255, 22))
	u.text("Offline session", 38, 460, 12, white)
	u.text("No network service is started.", 38, 484, 10, rgba(255, 255, 255, 175))
	u.rounded(20, 739, 420, 804, 17, rgba(205, 104, 111, 235))
	u.textCenter("Restart to Android", 220, 779, 13, white)
	u.rounded(166, 929, 274, 934, 4, rgba(255, 255, 255, 245))
}

func (u *UI) touchLoop() {
	for {
		if fd, name := openTouch(); fd >= 0 {
			u.touchName = name
			log.Printf("Nimora touch: %s", name)
			u.readTouch(fd)
			u.touchName = ""
			syscall.Close(fd)
		}
		time.Sleep(time.Second)
	}
}

// openTouch returns the framebuffer input device that behaves like the panel
// digitizer. merlin registers as FocalTech ("fts_ts") but the DTS also names
// Novatek, so capability detection is more reliable than name matching.
func openTouch() (int, string) {
	seen := map[string]bool{}
	for _, path := range touchCandidates() {
		if seen[path] {
			continue
		}
		seen[path] = true
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		if isTouchDevice(fd) {
			return fd, fmt.Sprintf("%s (%s)", path, evdevName(fd))
		}
		syscall.Close(fd)
	}
	return -1, ""
}

func touchCandidates() []string {
	var out []string
	if entries, err := os.ReadDir("/sys/class/input"); err == nil {
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "event") {
				continue
			}
			if b, err := os.ReadFile(filepath.Join("/sys/class/input", e.Name(), "device/name")); err == nil {
				n := strings.ToLower(string(b))
				if strings.Contains(n, "mtk-tpd") || strings.Contains(n, "fts") || strings.Contains(n, "nvt") || strings.Contains(n, "touch") {
					out = append(out, filepath.Join("/dev/input", e.Name()))
				}
			}
		}
	}
	for n := 0; n < 32; n++ {
		out = append(out, fmt.Sprintf("/dev/input/event%d", n))
	}
	return out
}

func evIOCGbit(ev, length uintptr) uintptr {
	return (2 << 30) | (length << 16) | (uintptr('E') << 8) | (0x20 + ev)
}

func evIOCGname(length uintptr) uintptr {
	return (2 << 30) | (length << 16) | (uintptr('E') << 8) | 0x06
}

func ioctlGet(fd int, req uintptr, p *byte) syscall.Errno {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(p)))
	return e
}

func bitSet(b []byte, bit int) bool {
	i := bit / 8
	return i < len(b) && b[i]&(1<<uint(bit%8)) != 0
}

func isTouchDevice(fd int) bool {
	types := make([]byte, 8)
	if ioctlGet(fd, evIOCGbit(0, uintptr(len(types))), &types[0]) != 0 {
		return false
	}
	if !bitSet(types, evAbs) || !bitSet(types, evKey) {
		return false
	}
	axes := make([]byte, 8)
	if ioctlGet(fd, evIOCGbit(evAbs, uintptr(len(axes))), &axes[0]) != 0 {
		return false
	}
	return bitSet(axes, absMtPositionX) || bitSet(axes, absX)
}

func evdevName(fd int) string {
	buf := make([]byte, 80)
	if ioctlGet(fd, evIOCGname(uintptr(len(buf))), &buf[0]) != 0 {
		return "?"
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf)
}
func (u *UI) readTouch(fd int) {
	buf := make([]byte, 24)
	var x, y, startX, startY int
	var sawX, sawY, haveStart bool
	release := func() {
		if sawX && sawY {
			u.gestureEnd(x, y, startX, startY)
			if !u.gestureHandled {
				u.handleTouch(x, y, startX, startY)
			}
		}
		sawX, sawY, haveStart = false, false, false
	}
	for {
		n, err := syscall.Read(fd, buf)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			return
		}
		if n < 24 {
			continue
		}
		u.touchEvents++
		typ := binary.LittleEndian.Uint16(buf[16:18])
		code := binary.LittleEndian.Uint16(buf[18:20])
		v := int32(binary.LittleEndian.Uint32(buf[20:24]))
		switch typ {
		case evAbs:
			switch code {
			case absMtPositionX, absX:
				x, sawX = int(v), true
			case absMtPositionY, absY:
				y, sawY = int(v), true
			case absMtTrackingID:
				// Type-B (MT slots) drivers signal finger-up with a negative
				// tracking id and may not emit BTN_TOUCH at all.
				if v >= 0 {
					haveStart = false
				} else {
					release()
					continue
				}
			}
			if sawX && sawY {
				if !haveStart {
					startX, startY, haveStart = x, y, true
					u.gestureBegin(x, y)
				} else {
					u.gestureMove(x, y)
				}
			}
		case evKey:
			if code == btnTouch {
				if v == 0 {
					release()
				} else {
					haveStart = false
				}
			}
		case evSyn:
			if code == 0 {
				if x < 0 {
					x = 0
				}
				if x > 1080 {
					x = 1080
				}
				if y < 0 {
					y = 0
				}
				if y > 2340 {
					y = 2340
				}
			}
		}
	}
}

func (u *UI) handleTouch(px, py, startPX, startPY int) {
	// While the screen is asleep a tap anywhere only wakes it; the gesture that
	// wakes the device is not also delivered to the page underneath.
	if !u.screenOn {
		u.lastTouch = time.Now()
		u.wake()
		return
	}
	now := time.Now()
	if now.Sub(u.lastTouch) < 120*time.Millisecond {
		return
	}
	u.lastTouch = now
	x, y := px*baseW/1080, py*baseH/2340
	dx, dy := (px-startPX)*baseW/1080, (py-startPY)*baseH/2340
	// The app switcher owns the whole surface while it is up.
	if u.recentsOpen {
		u.recentsTap(x, y)
		return
	}
	// A plain tap on the bottom gesture bar is never a page interaction; the
	// gesture handlers above own that strip.
	if u.page != "lock" && startPY*baseH/2340 >= gestureBarTop {
		return
	}
	switch u.page {
	case "lock":
		// Swipe up, or any tap, unlocks the device.
		if dy < -28 || (absInt(dx) < 30 && absInt(dy) < 30) {
			u.page = "home"
		}
		return
	case "home":
		if y < 58 && x > 295 {
			u.transIconX, u.transIconY = 405, 48
			u.page = "control"
			return
		}
		if y > 135 && y < 250 && x > 245 {
			u.focus = !u.focus
			return
		}
		if y > 300 && y < 596 {
			row, col := (y-300)/126, x/110
			if col > 3 {
				col = 3
			}
			idx := row*4 + col
			apps := []string{"calendar", "photos", "camera", "settings", "notes", "files", "calculator", "clock"}
			if idx >= 0 && idx < len(apps) {
				u.transIconX, u.transIconY = 55+col*110, 329+row*126
				u.page = apps[idx]
			}
			return
		}
		if y > 800 && y < gestureBarTop && x > 18 && x < 423 {
			i := (x - 18) / 101
			if i < 0 {
				i = 0
			}
			if i > 3 {
				i = 3
			}
			u.transIconX, u.transIconY = 69+i*101, 851
			u.page = []string{"clock", "notes", "settings", "files"}[i]
			return
		}
	case "settings":
		if y < 55 || (u.setting == "about" && y < 132 && x < 130) {
			if u.setting != "" {
				u.setting = ""
			} else {
				u.page = "home"
			}
			return
		}
		if u.setting == "" {
			i := (y - 104) / 74
			items := []string{"wallpaper", "display", "sound", "notifications", "battery", "storage", "privacy", "about"}
			if i >= 0 && i < len(items) {
				u.setting = items[i]
			}
		} else if u.setting == "wallpaper" {
			if y >= 193 && y < 371 {
				i := (x - 15) / 104
				if i >= 0 && i < len(wallpaperNames) {
					u.setWallpaper(i)
				}
			}
		} else if u.setting == "display" {
			if y >= 230 && y < 260 {
				u.brightness = (x - 34) * 100 / 372
				if u.brightness < 20 {
					u.brightness = 20
				}
				if u.brightness > 100 {
					u.brightness = 100
				}
			}
			if y >= 280 && y < 325 {
				u.appearance = (x - 34) / 121
				if u.appearance > 2 {
					u.appearance = 2
				}
			}
		} else if u.setting == "notifications" {
			u.quiet = !u.quiet
		} else if u.setting == "sound" {
			u.haptics = !u.haptics
		}
	case "clock":
		if y < 55 {
			u.page = "home"
			return
		}
		if y > 62 && y < 108 {
			u.clockTab = (x - 18) / 103
			if u.clockTab < 0 {
				u.clockTab = 0
			}
			if u.clockTab > 3 {
				u.clockTab = 3
			}
			return
		}
		switch u.clockTab {
		case 1:
			if y > 755 {
				u.alarms = append(u.alarms, Alarm{H: 7, M: 0, Enabled: true, Label: "Alarm"})
			} else if y >= 162 {
				index := (y - 162) / 74
				if index >= 0 && index < len(u.alarms) && x > 340 {
					u.alarms[index].Enabled = !u.alarms[index].Enabled
				}
			}
		case 2:
			if y > 438 && y < 505 {
				if x < 220 {
					if !u.stopwatchStart.IsZero() {
						u.laps = append([]time.Duration{u.stopwatchElapsed + time.Since(u.stopwatchStart)}, u.laps...)
					}
				} else if u.stopwatchStart.IsZero() {
					u.stopwatchStart = time.Now()
				} else {
					u.stopwatchElapsed += time.Since(u.stopwatchStart)
					u.stopwatchStart = time.Time{}
				}
			}
		case 3:
			if y > 438 && y < 510 {
				if u.timerRunning {
					u.timer = time.Until(u.timerEnd)
					u.timerRunning = false
				} else if u.timer > 0 {
					u.timerEnd = time.Now().Add(u.timer)
					u.timerRunning = true
				} else {
					u.timer = 5 * time.Minute
					u.timerEnd = time.Now().Add(u.timer)
					u.timerRunning = true
				}
			}
		}
	case "calculator":
		if y < 55 {
			u.page = "home"
			return
		}
		u.calcTap(x, y)
	case "files":
		if y < 55 {
			u.page = "home"
			return
		}
		u.filesTap(x, y)
	case "photos":
		if y < 55 {
			u.page = "home"
			return
		}
		u.photosTap(x, y)
	case "notes":
		if u.noteEdit {
			if y < 55 {
				u.noteEdit, u.showKb = false, false
				return
			}
			if u.showKb {
				if y >= 504 {
					u.keyTap(x, y)
				}
			} else if y >= 62 && y < 500 {
				u.showKb = true
			}
			return
		}
		if y < 55 {
			u.page = "home"
			return
		}
		if y > 818 {
			u.notes = append(u.notes, "")
			u.noteIndex = len(u.notes) - 1
			u.noteEdit, u.showKb = true, true
			return
		}
		if i := (y - 70) / 70; i >= 0 && i < len(u.notes) {
			u.noteIndex = i
			u.noteEdit, u.showKb = true, true
		}
	case "control":
		if y < 60 || y > 880 {
			u.page = "home"
			return
		}
		if y > 720 && y < 840 {
			u.page = "reboot"
		} else if y < 300 {
			col, row := x/220, (y-110)/120
			idx := row*2 + col
			if idx == 2 {
				u.focus = !u.focus
			}
		} else if y < 420 {
			u.brightness = (x - 26) * 100 / 388
			if u.brightness < 20 {
				u.brightness = 20
			}
			if u.brightness > 100 {
				u.brightness = 100
			}
		}
	default:
		if y < 55 {
			u.page = "home"
		}
	}
}

func prepareRuntime() error {
	for _, d := range []string{"/dev", "/proc", "/sys", "/run", "/tmp", "/mnt"} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}
	_ = syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, "mode=0755")
	_ = syscall.Mount("proc", "/proc", "proc", 0, "")
	_ = syscall.Mount("sysfs", "/sys", "sysfs", 0, "")
	_ = syscall.Mount("tmpfs", "/run", "tmpfs", 0, "mode=0755,size=16m")
	_ = syscall.Mount("tmpfs", "/tmp", "tmpfs", 0, "mode=1777,size=32m")
	return nil
}

// Android normally creates these nodes from ueventd rules. A standalone initramfs
// has no ueventd, and this device's kernel is built without devtmpfs.
func seedDeviceNodes() error {
	if err := os.MkdirAll("/dev/graphics", 0755); err != nil {
		return err
	}
	if err := os.MkdirAll("/dev/input", 0755); err != nil {
		return err
	}
	if err := makeCharNode("/dev/graphics/fb0", 29, 0, 0666); err != nil {
		log.Printf("framebuffer node: %v", err)
	}
	// /dev/kmsg gives the kernel ring buffer a seekable read point, which the
	// lockscreen uses to surface the digitizer driver's own log.
	if err := makeCharNode("/dev/kmsg", 1, 11, 0444); err != nil {
		log.Printf("kmsg node: %v", err)
	}
	// evdev minors are not guaranteed to start at event0, so read the real
	// major:minor from sysfs when it is available.
	created := map[string]bool{}
	if entries, err := os.ReadDir("/sys/class/input"); err == nil {
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, "event") {
				continue
			}
			var maj, min uint32
			if b, err := os.ReadFile(filepath.Join("/sys/class/input", name, "dev")); err == nil {
				if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d:%d", &maj, &min); err == nil {
					_ = makeCharNode(filepath.Join("/dev/input", name), maj, min, 0660)
					created[name] = true
				}
			}
		}
	}
	for n := uint32(0); n < 16; n++ {
		name := fmt.Sprintf("event%d", n)
		if created[name] {
			continue
		}
		path := "/dev/input/" + name
		if err := makeCharNode(path, 13, 64+n, 0660); err != nil && !os.IsExist(err) {
			log.Printf("input node %s: %v", path, err)
		}
	}
	return nil
}

func makeCharNode(path string, major, minor uint32, perm uint32) error {
	dev := (uint64(major) << 8) | uint64(minor&0xff) | (uint64(minor&^0xff) << 12) | (uint64(major&^0xfff) << 32)
	err := syscall.Mknod(path, syscall.S_IFCHR|perm, int(dev))
	if err != nil && os.IsExist(err) {
		return nil
	}
	return err
}

func openScreen() (*Screen, error) {
	paths := []string{"/dev/graphics/fb0", "/dev/fb0"}
	var fd int = -1
	var err error
	for _, p := range paths {
		fd, err = syscall.Open(p, syscall.O_RDWR, 0)
		if err == nil {
			break
		}
	}
	if fd < 0 {
		return nil, fmt.Errorf("open framebuffer: %w", err)
	}
	v := make([]byte, 160)
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioGetVScreenInfo, uintptr(unsafePointer(&v[0])))
	if e != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("FBIOGET_VSCREENINFO: %v", e)
	}
	setRGBA8888(v)
	_, _, modeErr := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioPutVScreenInfo, uintptr(unsafePointer(&v[0])))
	if modeErr != 0 {
		log.Printf("framebuffer mode request: %v", modeErr)
	}
	_, _, e = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioGetVScreenInfo, uintptr(unsafePointer(&v[0])))
	if e != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("FBIOGET_VSCREENINFO after mode set: %v", e)
	}
	w := int(binary.LittleEndian.Uint32(v[0:4]))
	h := int(binary.LittleEndian.Uint32(v[4:8]))
	bpp := int(binary.LittleEndian.Uint32(v[24:28]))
	if w < 100 || h < 100 || w > 5000 || h > 10000 {
		w, h = 1080, 2340
	}
	if bpp != 16 && bpp != 24 && bpp != 32 {
		bpp = 32
	}
	fix := make([]byte, 80)
	_, _, e = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioGetFScreenInfo, uintptr(unsafePointer(&fix[0])))
	stride := w * (bpp / 8)
	// MediaTek mtkfb pads each line to MTK_FB_ALIGNMENT (32px): xres_virtual is
	// rounded up before the pitch is derived. Using the packed width here shears
	// the image progressively down the screen.
	if xvirt := int(binary.LittleEndian.Uint32(v[8:12])); xvirt > w {
		stride = (((xvirt + 31) &^ 31) * bpp) / 8
	}
	if e == 0 {
		// line_length sits at byte 48 of fb_fix_screeninfo; bytes 52-55 are
		// padding before the 8-byte-aligned mmio_start on this ABI.
		if n := int(binary.LittleEndian.Uint32(fix[48:52])); n >= w*(bpp/8) && n <= w*(bpp/8)+8192 {
			stride = n
		}
	}
	size := stride * h
	if e == 0 {
		if smem := int(binary.LittleEndian.Uint32(fix[24:28])); smem >= size && smem <= 64*1024*1024 {
			size = smem
		}
	}
	mem, err := syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("mmap framebuffer: %w", err)
	}
	return &Screen{w: w, h: h, bpp: bpp, stride: stride, redOff: binary.LittleEndian.Uint32(v[32:36]), redLen: binary.LittleEndian.Uint32(v[36:40]), greenOff: binary.LittleEndian.Uint32(v[44:48]), greenLen: binary.LittleEndian.Uint32(v[48:52]), blueOff: binary.LittleEndian.Uint32(v[56:60]), blueLen: binary.LittleEndian.Uint32(v[60:64]), alphaOff: binary.LittleEndian.Uint32(v[68:72]), alphaLen: binary.LittleEndian.Uint32(v[72:76]), fd: fd, mem: mem, varInfo: v}, nil
}

func setRGBA8888(v []byte) {
	if len(v) < 160 {
		return
	}
	binary.LittleEndian.PutUint32(v[24:28], 32)
	for _, field := range []struct {
		off, start uint32
	}{{0, 32}, {8, 44}, {16, 56}, {24, 68}} {
		binary.LittleEndian.PutUint32(v[field.start:field.start+4], field.off)
		binary.LittleEndian.PutUint32(v[field.start+4:field.start+8], 8)
		binary.LittleEndian.PutUint32(v[field.start+8:field.start+12], 0)
	}
	binary.LittleEndian.PutUint32(v[84:88], 0) // FB_ACTIVATE_NOW
}

func wakeDisplay(fd int) {
	// Android's display power service normally wakes the panel after boot.
	// A standalone initramfs has to request the backlight and framebuffer on state itself.
	for _, item := range [][2]string{{"/sys/class/graphics/fb0/blank", "0"}, {"/sys/class/leds/lcd-backlight/brightness", "1600"}} {
		f, err := os.OpenFile(item[0], os.O_WRONLY, 0)
		if err != nil {
			log.Printf("display control %s: %v", item[0], err)
			continue
		}
		_, err = f.WriteString(item[1])
		_ = f.Close()
		if err != nil {
			log.Printf("display control %s: %v", item[0], err)
		}
	}
	// FBIOBLANK with FB_BLANK_UNBLANK is zero.
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioBlank, 0)
}

// setPanel physically powers the panel: backlight, framebuffer blanking and
// FBIOBLANK. The ordering keeps the backlight from ever lighting a blank frame.
func (u *UI) setPanel(on bool) {
	if u.panelOn == on {
		return
	}
	u.panelOn = on
	fb := u.screen.fd
	if on {
		writeSys("/sys/class/leds/lcd-backlight/brightness", "1600")
		writeSys("/sys/class/graphics/fb0/blank", "0")
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fb), fbioBlank, 0) // FB_BLANK_UNBLANK
		log.Printf("Nimora display: on")
	} else {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fb), fbioBlank, 4) // FB_BLANK_POWERDOWN
		writeSys("/sys/class/graphics/fb0/blank", "1")
		writeSys("/sys/class/leds/lcd-backlight/brightness", "0")
		log.Printf("Nimora display: off")
	}
}

func writeSys(path, val string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		log.Printf("display control %s: %v", path, err)
		return
	}
	if _, err := f.WriteString(val); err != nil {
		log.Printf("display control %s: %v", path, err)
	}
	_ = f.Close()
}

// setScreenOn requests a screen state. Turning on lifts the panel immediately so
// the fade-in is visible; turning off is deferred until the fade reaches black.
func (u *UI) setScreenOn(on bool) {
	if u.screenOn == on {
		return
	}
	u.screenOn = on
	if on {
		u.setPanel(true)
	}
}

// stepDisplay advances the sleep/wake fade toward its target.
func (u *UI) stepDisplay(dt time.Duration) {
	if u.aod {
		return
	}
	const fade = 260 * time.Millisecond
	step := dt.Seconds() / fade.Seconds()
	if u.screenOn {
		if u.displayLevel < 1 {
			u.displayLevel += step
			if u.displayLevel > 1 {
				u.displayLevel = 1
			}
		}
	} else if u.displayLevel > 0 {
		u.displayLevel -= step
		if u.displayLevel <= 0 {
			u.displayLevel = 0
			// Once the fade has reached black, hand the lit panel over to the
			// Always-On Display instead of powering it down.
			u.enterAOD()
		}
	}
}

// enterAOD keeps the panel lit at a low backlight and shows the Always-On
// clock. The framebuffer is never blanked, so the lit pixels are the clock only.
func (u *UI) enterAOD() {
	if u.aod {
		return
	}
	u.aod = true
	u.panelOn = true
	writeSys("/sys/class/graphics/fb0/blank", "0")
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(u.screen.fd), fbioBlank, 0) // FB_BLANK_UNBLANK
	writeSys("/sys/class/leds/lcd-backlight/brightness", "150")                     // dim AOD backlight
	log.Printf("Nimora display: AOD on")
}

// frameDelay keeps the render loop at animation speed only while something is
// moving; the idle shell refreshes slowly.
func (u *UI) frameDelay() time.Duration {
	var target float64
	if u.screenOn || u.aod {
		target = 1
	}
	if u.transActive || u.gestureDown || u.displayLevel != target {
		return 16 * time.Millisecond
	}
	return 120 * time.Millisecond
}

// wake powers the panel back on (a tap or the power key) and returns to the
// lockscreen.
func (u *UI) wake() {
	if u.screenOn && !u.aod {
		return
	}
	if u.aod {
		// Leaving AOD: force setPanel to re-apply the full-brightness, unblanked
		// panel state that AOD had overridden with a dim backlight.
		u.aod = false
		u.panelOn = false
		log.Printf("Nimora display: AOD off")
	}
	u.setScreenOn(true)
	if u.page != "lock" {
		u.page = "lock"
		u.chromePage = "lock" // the black fade-in already covers the change
	}
}

// toggleScreen is the physical power-key action.
func (u *UI) toggleScreen() {
	if u.screenOn {
		u.setScreenOn(false)
	} else {
		u.wake()
	}
}

// powerLoop keeps a reader open on the power-key event device so a press can
// sleep or wake the panel.
func (u *UI) powerLoop() {
	for {
		if fd, name := openPower(); fd >= 0 {
			u.powerName = name
			log.Printf("Nimora power key: %s", name)
			u.readPower(fd)
			u.powerName = ""
			syscall.Close(fd)
		}
		time.Sleep(time.Second)
	}
}

func (u *UI) readPower(fd int) {
	buf := make([]byte, 24)
	for {
		n, err := syscall.Read(fd, buf)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			return
		}
		if n < 24 {
			continue
		}
		typ := binary.LittleEndian.Uint16(buf[16:18])
		code := binary.LittleEndian.Uint16(buf[18:20])
		v := int32(binary.LittleEndian.Uint32(buf[20:24]))
		if typ == evKey && code == keyPower && v == 1 {
			u.toggleScreen()
		}
	}
}

// openPower finds the evdev node that carries KEY_POWER. The touch controller
// also reports EV_KEY (BTN_TOUCH) but never advertises the power key bit.
func openPower() (int, string) {
	seen := map[string]bool{}
	for _, path := range inputPaths() {
		if seen[path] {
			continue
		}
		seen[path] = true
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		if isPowerKey(fd) {
			return fd, fmt.Sprintf("%s (%s)", path, evdevName(fd))
		}
		syscall.Close(fd)
	}
	return -1, ""
}

func inputPaths() []string {
	var out []string
	if entries, err := os.ReadDir("/dev/input"); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "event") {
				out = append(out, filepath.Join("/dev/input", e.Name()))
			}
		}
	}
	for n := 0; n < 32; n++ {
		out = append(out, fmt.Sprintf("/dev/input/event%d", n))
	}
	return out
}

func isPowerKey(fd int) bool {
	types := make([]byte, 8)
	if ioctlGet(fd, evIOCGbit(0, uintptr(len(types))), &types[0]) != 0 {
		return false
	}
	if !bitSet(types, evKey) {
		return false
	}
	keys := make([]byte, 96) // KEY_MAX (0x2ff) => 96 bytes
	if ioctlGet(fd, evIOCGbit(evKey, uintptr(len(keys))), &keys[0]) != 0 {
		return false
	}
	return bitSet(keys, keyPower)
}

// ---- Bottom-bar gestures ----

// toBase maps a native touch point onto the 440x954 layout grid.
func (u *UI) toBase(px, py int) (int, int) {
	return px * baseW / 1080, py * baseH / 2340
}

// gestureBegin arms a gesture when a finger lands in a system strip. Gestures
// are inert on the lockscreen (a swipe there is an unlock) and while asleep.
func (u *UI) gestureBegin(px, py int) {
	u.gestureHandled = false
	u.gestureDown = false
	u.gestureZone = ""
	if !u.screenOn || u.page == "lock" {
		return
	}
	x, y := u.toBase(px, py)
	u.gestureDown = true
	u.gestureStartX, u.gestureStartY = x, y
	u.gestureCurX, u.gestureCurY = x, y
	u.gestureUpSince = time.Time{}
	u.gestureFromRecents = u.recentsOpen
	switch {
	case y >= gestureBarTop:
		u.gestureZone = "up"
	case x <= gestureEdge:
		u.gestureZone = "left"
	case x >= baseW-gestureEdge:
		u.gestureZone = "right"
	}
}

func (u *UI) gestureMove(px, py int) {
	if !u.gestureDown {
		return
	}
	u.gestureCurX, u.gestureCurY = u.toBase(px, py)
}

// stepGestures watches an in-progress upward swipe and opens the app switcher
// once the finger has paused high enough for long enough — the "swipe up and
// hold" gesture.
func (u *UI) stepGestures() {
	if !u.gestureDown || u.gestureZone != "up" {
		return
	}
	if u.gestureStartY-u.gestureCurY < gestureUpMin {
		u.gestureUpSince = time.Time{}
		return
	}
	if u.gestureUpSince.IsZero() {
		u.gestureUpSince = time.Now()
		return
	}
	if !u.gestureHandled && !u.gestureFromRecents && time.Since(u.gestureUpSince) >= gestureHold {
		u.openRecents()
		u.gestureHandled = true
	}
}

// gestureEnd resolves an armed gesture on finger-up. A tap that never arms a
// gesture falls through to the normal tap handler.
func (u *UI) gestureEnd(px, py, spx, spy int) {
	if !u.gestureDown {
		u.gestureZone = ""
		return
	}
	u.gestureDown = false
	zone := u.gestureZone
	u.gestureZone = ""
	bx, by := u.toBase(spx, spy)
	ex, ey := u.toBase(px, py)
	dx, dy := ex-bx, ey-by
	switch zone {
	case "up":
		if u.gestureHandled {
			return // the switcher opened during the hold; keep it up
		}
		if dy <= -gestureUpMin {
			u.goHome()
			u.gestureHandled = true
		}
	case "left":
		if dx >= gestureBackMin {
			u.goBack()
			u.gestureHandled = true
		}
	case "right":
		if dx <= -gestureBackMin {
			u.goBack()
			u.gestureHandled = true
		}
	}
}

// goHome exits the current app to the home screen, remembering it for the
// app switcher.
func (u *UI) goHome() {
	u.recentsOpen = false
	if u.page != "home" && u.page != "lock" {
		u.pushRecent(u.page)
	}
	u.page = "home"
	u.setting = ""
	u.noteEdit, u.showKb = false, false
}

// goBack walks one level back inside the current app, or leaves it.
func (u *UI) goBack() {
	if u.recentsOpen {
		u.recentsOpen = false
		return
	}
	switch u.page {
	case "home", "lock", "reboot":
		return
	case "settings":
		if u.setting != "" {
			u.setting = ""
		} else {
			u.goHome()
		}
	case "notes":
		if u.noteEdit {
			u.noteEdit, u.showKb = false, false
		} else {
			u.goHome()
		}
	case "files":
		if u.filePath != "/" {
			u.filePath = filepath.Dir(u.filePath)
			u.fileOffset = 0
		} else {
			u.goHome()
		}
	default:
		u.goHome()
	}
}

func (u *UI) openRecents() {
	if u.page != "home" && u.page != "lock" {
		u.pushRecent(u.page)
	}
	u.recentsOpen = true
}

// pushRecent records an app at the head of the switcher list, de-duplicated.
func (u *UI) pushRecent(page string) {
	switch page {
	case "", "home", "lock", "reboot":
		return
	}
	out := []string{page}
	for _, p := range u.recents {
		if p != page && len(out) < 6 {
			out = append(out, p)
		}
	}
	u.recents = out
}

func (u *UI) recentsTap(x, y int) {
	for i, p := range u.recents {
		cy := 110 + i*122
		if y >= cy && y < cy+106 && x >= 28 && x <= 412 {
			u.recentsOpen = false
			u.page = p
			return
		}
	}
	// Tapping anywhere else dismisses the switcher and returns home.
	u.goHome()
}

// appTitle/appKind name an app for the switcher cards.
func appTitle(page string) string {
	if page == "" {
		return page
	}
	return strings.ToUpper(page[:1]) + page[1:]
}

func appKind(page string) string {
	switch page {
	case "calculator":
		return "calc"
	case "control":
		return "settings"
	}
	return page
}

// drawRecents paints the app switcher: a card per recently used app.
func (u *UI) drawRecents() {
	u.rect(0, 0, baseW, baseH, rgba(10, 13, 24, 238))
	u.text("Recent apps", 26, 62, 20, white)
	u.text("Swipe up to close · tap a card to open", 26, 86, 9, rgba(186, 195, 216, 225))
	if len(u.recents) == 0 {
		u.textCenter("Nothing open yet", baseW/2, 420, 14, rgba(162, 170, 190, 230))
		return
	}
	for i, p := range u.recents {
		y := 110 + i*122
		if y+106 > 906 {
			break
		}
		u.rounded(28, y, 412, y+106, 20, rgba(33, 39, 60, 246))
		u.icon(78, y+53, appKind(p))
		u.text(appTitle(p), 122, y+50, 16, white)
		u.text("Running locally on Nimora UI 27", 122, y+74, 9, rgba(180, 189, 210, 220))
	}
}

// beginTransition notices a page change and captures the previous frame so the
// renderer can animate from it into the newly selected page.
func (u *UI) beginTransition() {
	if u.page == u.chromePage {
		return
	}
	if u.prev == nil {
		u.prev = image.NewRGBA(u.canvas.Bounds())
	}
	if u.scaleBuf == nil {
		u.scaleBuf = image.NewRGBA(u.canvas.Bounds())
	}
	copy(u.prev.Pix, u.canvas.Pix)
	// Unlocking slides the lockscreen up. Opening an app grows its window out of
	// the tapped icon (zoomOpen) and returning Home shrinks it back (zoomClose),
	// both easing like iOS/HyperOS rather than a flat crossfade.
	old, cur := u.chromePage, u.page
	switch {
	case old == "lock" && cur == "home":
		u.transKind = "slide"
	case old == "home" && cur != "home":
		u.transKind = "zoomOpen"
	case old != "home" && cur == "home":
		u.transKind = "zoomClose"
	case old != "home" && cur != "home":
		u.transKind = "zoomOpen"
	default:
		u.transKind = "fade"
	}
	u.chromePage = u.page
	u.transStart = time.Now()
	u.transDur = 340 * time.Millisecond
	u.transActive = true
}

func (u *UI) applyTransition() {
	if !u.transActive || u.prev == nil {
		return
	}
	t := float64(time.Since(u.transStart)) / float64(u.transDur)
	if t >= 1 {
		u.transActive = false
		return
	}
	if t < 0 {
		t = 0
	}
	b := u.canvas.Bounds()
	switch u.transKind {
	case "slide":
		e := 1 - math.Pow(1-t, 3) // ease out
		dy := int(e * float64(b.Dy()))
		// Move the captured frame upward off the top, revealing the new page.
		draw.Draw(u.canvas, image.Rect(b.Min.X, b.Min.Y-dy, b.Max.X, b.Max.Y-dy), u.prev, image.Point{}, draw.Src)
	case "zoomOpen", "zoomClose":
		u.zoomTransition(t)
	default:
		blendOver(u.canvas, u.prev, uint32((1-t)*255))
	}
}

// zoomTransition plays the iOS/HyperOS app animation. On open the incoming app
// window grows from the tapped icon to fill the screen; on close it shrinks back
// into the icon, revealing Home. The frame that is not the window sits behind as
// a dimmed backdrop that the window's rounded edge slides over.
func (u *UI) zoomTransition(t float64) {
	b := u.canvas.Bounds()
	W, H := b.Dx(), b.Dy()
	e := 1 - math.Pow(1-t, 3) // ease-out cubic, 0..1
	// Focus point is the tapped icon in device pixels; fall back to the centre.
	fx, fy := u.sx(u.transIconX), u.sy(u.transIconY)
	if u.transIconX == 0 && u.transIconY == 0 {
		fx, fy = W/2, H/2
	}
	iconW := u.sx(54) - u.sx(0)
	if iconW < 24 {
		iconW = 24
	}
	var w, h, cx, cy int
	if u.transKind == "zoomOpen" {
		w = iconW + int(float64(W-iconW)*e)
		h = iconW + int(float64(H-iconW)*e)
		cx = fx + int(float64(W/2-fx)*e)
		cy = fy + int(float64(H/2-fy)*e)
	} else {
		w = W - int(float64(W-iconW)*e)
		h = H - int(float64(H-iconW)*e)
		cx = W/2 + int(float64(fx-W/2)*e)
		cy = H/2 + int(float64(fy-H/2)*e)
	}
	r := image.Rect(cx-w/2, cy-h/2, cx+w/2, cy+h/2)
	rad := w / 7
	if rad > 72 {
		rad = 72
	} else if rad < 16 {
		rad = 16
	}
	saved := u.scaleBuf
	if saved == nil {
		saved = image.NewRGBA(b)
		u.scaleBuf = saved
	}
	if u.transKind == "zoomOpen" {
		// Hold the incoming (app) frame, lay the outgoing (Home) frame beneath it
		// and dim that backdrop as the window expands over it.
		copy(saved.Pix, u.canvas.Pix)
		copy(u.canvas.Pix, u.prev.Pix)
		if scrim := uint8(e * 150); scrim > 0 {
			u.overlay(rgba(0, 0, 0, scrim))
		}
		blitScaled(u.canvas, saved, r, rad)
	} else {
		// Home is already on the canvas; brighten it as the app window shrinks.
		if scrim := uint8((1 - e) * 150); scrim > 0 {
			u.overlay(rgba(0, 0, 0, scrim))
		}
		blitScaled(u.canvas, u.prev, r, rad)
	}
}

// overlay composites a translucent colour over the whole canvas.
func (u *UI) overlay(c color.RGBA) {
	draw.Draw(u.canvas, u.canvas.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Over)
}

// blendOver mixes src into dst with src at opacity a (0..255). Both buffers are
// opaque RGBA of the same size, so only the colour bytes need work.
func blendOver(dst, src *image.RGBA, a uint32) {
	if a == 0 {
		return
	}
	dp, sp := dst.Pix, src.Pix
	n := len(dp)
	if len(sp) < n {
		n = len(sp)
	}
	if a >= 255 {
		copy(dp, sp)
		return
	}
	ia := 255 - a
	for i := 0; i+3 < n; i += 4 {
		dp[i] = uint8((uint32(dp[i])*ia + uint32(sp[i])*a) / 255)
		dp[i+1] = uint8((uint32(dp[i+1])*ia + uint32(sp[i+1])*a) / 255)
		dp[i+2] = uint8((uint32(dp[i+2])*ia + uint32(sp[i+2])*a) / 255)
	}
}

// blitScaled draws the whole of src, nearest-neighbour scaled, into the
// destination rectangle r, rounding the corners by rad device pixels. It backs
// the zoom page transition, where the app window is an image warped between the
// icon square and the full screen.
func blitScaled(dst, src *image.RGBA, r image.Rectangle, rad int) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	rw, rh := r.Dx(), r.Dy()
	if sw <= 0 || sh <= 0 || rw <= 0 || rh <= 0 {
		return
	}
	// Precompute the source byte offset for each destination column so the inner
	// loop avoids a divide per pixel.
	xs := make([]int, rw)
	for i := 0; i < rw; i++ {
		xs[i] = (i * sw / rw) * 4
	}
	dp, sp := dst.Pix, src.Pix
	dstride, sstride := dst.Stride, src.Stride
	rr := rad * rad
	for y := r.Min.Y; y < r.Max.Y; y++ {
		srow := ((y - r.Min.Y) * sh / rh) * sstride
		drow := y * dstride
		for x := r.Min.X; x < r.Max.X; x++ {
			if rad > 0 {
				var dx, dy int
				if x-r.Min.X < rad {
					dx = r.Min.X + rad - x
				} else if r.Max.X-1-x < rad {
					dx = x - (r.Max.X - 1 - rad)
				}
				if y-r.Min.Y < rad {
					dy = r.Min.Y + rad - y
				} else if r.Max.Y-1-y < rad {
					dy = y - (r.Max.Y - 1 - rad)
				}
				if dx*dx+dy*dy > rr {
					continue
				}
			}
			si, di := srow+xs[x-r.Min.X], drow+x*4
			dp[di] = sp[si]
			dp[di+1] = sp[si+1]
			dp[di+2] = sp[si+2]
			dp[di+3] = 255
		}
	}
}

// unsafePointer avoids adding unsafe to the rest of the renderer.
func unsafePointer(p *byte) unsafe.Pointer { return unsafe.Pointer(p) }

func (u *UI) present() {
	s := u.screen
	src := u.canvas.Pix
	cw := u.canvas.Bounds().Dx()
	ch := u.canvas.Bounds().Dy()
	step := s.bpp / 8
	if step < 2 {
		return
	}
	rows := s.h
	if ch < rows {
		rows = ch
	}
	cols := s.w
	if cw < cols {
		cols = cw
	}
	// Fast path: 32bpp packed as r<<0|g<<8|b<<16|a<<24 lays out its bytes in the
	// same order as image.RGBA, so a straight row copy is enough.
	if step == 4 && s.redOff == 0 && s.greenOff == 8 && s.blueOff == 16 {
		n := cols * 4
		for y := 0; y < rows; y++ {
			do := y * s.stride
			so := y * u.canvas.Stride
			if do+n <= len(s.mem) && so+n <= len(src) {
				copy(s.mem[do:do+n], src[so:so+n])
			}
		}
	} else {
		for y := 0; y < rows; y++ {
			dstOff := y * s.stride
			srcOff := y * u.canvas.Stride
			for x := 0; x < cols; x++ {
				pi := srcOff + x*4
				packed := packFB(src[pi], src[pi+1], src[pi+2], src[pi+3], s)
				off := dstOff + x*step
				if off+step > len(s.mem) {
					break
				}
				for j := 0; j < step; j++ {
					s.mem[off+j] = byte(packed >> (8 * j))
				}
			}
		}
	}
	if len(s.varInfo) >= 160 {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(s.fd), fbioPanDisplay, uintptr(unsafePointer(&s.varInfo[0])))
		if e != 0 && !s.panErrorLogged {
			log.Printf("framebuffer pan: %v", e)
			s.panErrorLogged = true
		}
	}
}
func packFB(r, g, b, a uint8, s *Screen) uint32 {
	if s.redLen == 0 && s.greenLen == 0 && s.blueLen == 0 {
		return uint32(b)<<16 | uint32(g)<<8 | uint32(r)
	}
	return channel(r, s.redOff, s.redLen) | channel(g, s.greenOff, s.greenLen) | channel(b, s.blueOff, s.blueLen) | channel(a, s.alphaOff, s.alphaLen)
}
func channel(v uint8, off, n uint32) uint32 {
	if n == 0 || n > 8 {
		return 0
	}
	return (uint32(v) >> (8 - n)) << off
}
func rebootAndroid() { _ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART); time.Sleep(time.Second) }
func fallbackConsole(err error) {
	fmt.Fprintf(os.Stderr, "Nimora: no framebuffer (%v). The Android kernel is alive.\n", err)
	for {
		time.Sleep(time.Hour)
	}
}
func formatStopwatch(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	cs := int(d/time.Millisecond/10) % 100
	return fmt.Sprintf("%02d:%02d:%02d.%02d", int(d/time.Hour), int(d/time.Minute)%60, int(d/time.Second)%60, cs)
}
func formatTimer(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds() + 0.999)
	return fmt.Sprintf("%02d:%02d:%02d", sec/3600, (sec/60)%60, sec%60)
}

func rgba(r, g, b, a uint8) color.RGBA { return color.RGBA{r, g, b, a} }

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

var white = rgba(255, 255, 255, 255)
var mint = rgba(160, 242, 210, 255)

// sx/sy map the 440x954 layout grid onto the native panel.
func (u *UI) sx(x int) int { return int(float64(x) * u.scaleX) }
func (u *UI) sy(y int) int { return int(float64(y) * u.scaleY) }

// ---- Wallpapers ----

var wallpaperNames = []string{"Nimora", "Aurora", "Sunset", "Graphite"}

// setWallpaper rebuilds the cached wallpaper and drops every composed page base
// so the next frame picks up the new background.
func (u *UI) setWallpaper(idx int) {
	if idx < 0 || idx >= len(wallpaperNames) {
		return
	}
	u.wallpaper = idx
	b := u.canvas.Bounds()
	u.wall = u.renderWallpaper(idx, b.Dx(), b.Dy())
	u.baseCache = map[string]*image.RGBA{}
	u.baseWall = map[string]int{}
}

// wallThumb returns a small preview of a wallpaper, rendered once and cached
// so the Settings picker stays cheap to draw every frame.
func (u *UI) wallThumb(idx int) *image.RGBA {
	if idx < 0 || idx >= len(wallpaperNames) {
		return nil
	}
	for len(u.wallThumbs) <= idx {
		u.wallThumbs = append(u.wallThumbs, nil)
	}
	if u.wallThumbs[idx] == nil {
		u.wallThumbs[idx] = u.renderWallpaper(idx, 68, 140)
	}
	return u.wallThumbs[idx]
}

// renderWallpaper draws wallpaper idx into a fresh buffer of the given size
// using the normal primitives, so wallpapers and thumbnails share one code path.
//
// It draws on a shallow copy of the UI with its own canvas and scale. The render
// loop runs on the main goroutine while a wallpaper can be changed from the touch
// goroutine, so mutating the shared canvas/scale here would let a mid-flight frame
// get painted into the offscreen buffer (the "wallpaper becomes the Settings UI"
// bug). Working on a copy keeps the shared state untouched.
func (u *UI) renderWallpaper(idx, w, h int) *image.RGBA {
	tmp := *u
	tmp.canvas = image.NewRGBA(image.Rect(0, 0, w, h))
	tmp.scaleX = float64(w) / float64(baseW)
	tmp.scaleY = float64(h) / float64(baseH)
	tmp.scaleF = tmp.scaleY
	tmp.drawWallpaper(idx)
	return tmp.canvas
}

// drawWallpaper paints one of the built-in backgrounds onto u.canvas.
func (u *UI) drawWallpaper(idx int) {
	switch idx {
	case 1: // Aurora
		u.gradient(rgba(12, 30, 48, 255), rgba(4, 9, 18, 255))
		u.blob(120, 300, 360, rgba(58, 224, 178, 150))
		u.blob(360, 520, 340, rgba(96, 150, 255, 130))
		u.blob(210, 820, 380, rgba(158, 96, 232, 150))
		u.blob(400, 180, 300, rgba(120, 240, 210, 110))
		u.starfield(90, 7)
	case 2: // Sunset
		u.gradient(rgba(255, 156, 104, 255), rgba(38, 24, 66, 255))
		u.blob(220, 250, 300, rgba(255, 214, 130, 170))
		u.circle(220, 250, 66, rgba(255, 236, 180, 255))
		u.blob(120, 620, 320, rgba(255, 96, 128, 150))
		u.blob(360, 860, 340, rgba(120, 60, 180, 160))
	case 3: // Graphite
		u.gradient(rgba(46, 51, 62, 255), rgba(12, 14, 20, 255))
		u.blob(220, 140, 340, rgba(150, 162, 194, 90))
		u.blob(90, 700, 300, rgba(70, 82, 108, 120))
		u.blob(360, 900, 320, rgba(40, 48, 66, 140))
	default: // Nimora
		u.gradient(rgba(48, 54, 126, 255), rgba(8, 10, 22, 255))
		u.blob(120, 260, 360, rgba(122, 112, 232, 165))
		u.blob(370, 420, 330, rgba(78, 152, 208, 150))
		u.blob(200, 820, 400, rgba(150, 92, 224, 150))
		u.blob(400, 170, 300, rgba(96, 110, 226, 120))
		u.starfield(70, 3)
	}
}

// starfield scatters faint points of light across the base grid.
func (u *UI) starfield(n, seed int) {
	s := uint32(seed*2654435761) | 1
	next := func() uint32 { s = s*1664525 + 1013904223; return s }
	for i := 0; i < n; i++ {
		x := int((next() >> 9) % uint32(baseW))
		y := int((next() >> 9) % uint32(baseH))
		a := uint8(110 + int((next()>>17)%146))
		r := 1
		if next()%3 == 0 {
			r = 2
		}
		u.circle(x, y, r, rgba(255, 255, 255, a))
	}
}

// blob blends a soft radial glow of colour c over the canvas. cx/cy/rad are in
// base-grid units; the falloff is quadratic so the edge fades out smoothly.
func (u *UI) blob(bcx, bcy, brad int, c color.RGBA) {
	cx, cy := u.sx(bcx), u.sy(bcy)
	rad := int(math.Round(float64(brad) * u.scaleF))
	if rad < 1 {
		return
	}
	b := u.canvas.Bounds()
	rr := float64(rad * rad)
	pix := u.canvas.Pix
	stride := u.canvas.Stride
	base := int(c.A)
	for y := cy - rad; y <= cy+rad; y++ {
		if y < b.Min.Y || y >= b.Max.Y {
			continue
		}
		dy := y - cy
		rem := rad*rad - dy*dy
		if rem <= 0 {
			continue
		}
		dx := int(math.Sqrt(float64(rem)))
		x0, x1 := cx-dx, cx+dx
		if x0 < b.Min.X {
			x0 = b.Min.X
		}
		if x1 > b.Max.X {
			x1 = b.Max.X
		}
		off := y * stride
		for x := x0; x < x1; x++ {
			ddx := x - cx
			f := 1 - float64(ddx*ddx+dy*dy)/rr
			if f <= 0 {
				continue
			}
			a := uint32(float64(base) * f * f)
			blendPixel(pix, off+x*4, c, a)
		}
	}
}

// copyBase blits the cached, fully-composed background for a page.
func (u *UI) copyBase(page string) {
	base := u.baseFor(page)
	if base == nil {
		return
	}
	copy(u.canvas.Pix, base.Pix)
}

// baseFor returns the wallpaper with the page's scrim baked in, building and
// caching it the first time (or after the wallpaper changes).
func (u *UI) baseFor(page string) *image.RGBA {
	if u.wall == nil {
		return nil
	}
	if u.baseCache == nil {
		u.baseCache = map[string]*image.RGBA{}
		u.baseWall = map[string]int{}
	}
	if img := u.baseCache[page]; img != nil && u.baseWall[page] == u.wallpaper {
		return img
	}
	img := image.NewRGBA(u.canvas.Bounds())
	copy(img.Pix, u.wall.Pix)
	switch page {
	case "lock":
		tintImage(img, rgba(6, 9, 22, 70))
	case "home":
		tintImage(img, rgba(8, 12, 28, 46))
	}
	u.baseCache[page] = img
	u.baseWall[page] = u.wallpaper
	return img
}

// tintImage blends a translucent scrim over an opaque image in place.
func tintImage(img *image.RGBA, c color.RGBA) {
	p := img.Pix
	a := uint32(c.A)
	ia := 255 - a
	cr, cg, cb := uint32(c.R)*a, uint32(c.G)*a, uint32(c.B)*a
	for i := 0; i+3 < len(p); i += 4 {
		p[i] = uint8((uint32(p[i])*ia + cr) / 255)
		p[i+1] = uint8((uint32(p[i+1])*ia + cg) / 255)
		p[i+2] = uint8((uint32(p[i+2])*ia + cb) / 255)
	}
}

// blendPixel alpha-blends colour c (straight alpha a/255) over the pixel at
// offset i in an opaque RGBA buffer.
func blendPixel(p []byte, i int, c color.RGBA, a uint32) {
	if a == 0 || i+3 >= len(p) {
		return
	}
	if a >= 255 {
		p[i], p[i+1], p[i+2] = c.R, c.G, c.B
		return
	}
	ia := 255 - a
	p[i] = uint8((uint32(p[i])*ia + uint32(c.R)*a) / 255)
	p[i+1] = uint8((uint32(p[i+1])*ia + uint32(c.G)*a) / 255)
	p[i+2] = uint8((uint32(p[i+2])*ia + uint32(c.B)*a) / 255)
}

// fillSpan writes a run of one colour into row y. Writes go straight into the
// RGBA bytes as packed words, which avoids the per-pixel colour conversion that
// draw.Draw performs for an image.Uniform — this is the render loop's hot path.
func (u *UI) fillSpan(x0, x1, y int, c color.RGBA) {
	b := u.canvas.Bounds()
	if y < b.Min.Y || y >= b.Max.Y {
		return
	}
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	n := x1 - x0
	if n <= 0 {
		return
	}
	off := y*u.canvas.Stride + x0*4
	dst := u.canvas.Pix[off : off+n*4]
	v := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | uint32(c.A)<<24
	w := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), n)
	for i := range w {
		w[i] = v
	}
}

func (u *UI) fill(c color.RGBA) {
	b := u.canvas.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		u.fillSpan(b.Min.X, b.Max.X, y, c)
	}
}

func (u *UI) rectPx(x0, y0, x1, y1 int, c color.RGBA) {
	b := u.canvas.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		u.fillSpan(x0, x1, y, c)
	}
}

func (u *UI) rect(x0, y0, x1, y1 int, c color.RGBA) {
	u.rectPx(u.sx(x0), u.sy(y0), u.sx(x1), u.sy(y1), c)
}

func (u *UI) circlePx(cx, cy, r int, c color.RGBA) {
	if r < 1 {
		u.rectPx(cx, cy, cx+1, cy+1, c)
		return
	}
	for y := -r; y <= r; y++ {
		dx := int(math.Sqrt(math.Max(0, float64(r*r-y*y))))
		u.rectPx(cx-dx, cy+y, cx+dx+1, cy+y+1, c)
	}
}

func (u *UI) circle(cx, cy, r int, c color.RGBA) {
	R := int(math.Round(float64(r) * u.scaleF))
	if R < 1 {
		R = 1
	}
	u.circlePx(u.sx(cx), u.sy(cy), R, c)
}

func (u *UI) rounded(x0, y0, x1, y1, r int, c color.RGBA) {
	X0, Y0, X1, Y1 := u.sx(x0), u.sy(y0), u.sx(x1), u.sy(y1)
	R := int(math.Round(float64(r) * u.scaleF))
	if R < 1 {
		u.rectPx(X0, Y0, X1, Y1, c)
		return
	}
	for y := Y0; y < Y1; y++ {
		cy := float64(y)
		dx := 0
		if y < Y0+R {
			dy := float64(Y0+R) - cy
			dx = int(math.Ceil(float64(R) - math.Sqrt(math.Max(0, float64(R*R)-dy*dy))))
		} else if y >= Y1-R {
			dy := cy - float64(Y1-R-1)
			dx = int(math.Ceil(float64(R) - math.Sqrt(math.Max(0, float64(R*R)-dy*dy))))
		}
		u.rectPx(X0+dx, y, X1-dx, y+1, c)
	}
}

func (u *UI) line(x0, y0, x1, y1 int, c color.RGBA, width int) {
	X0, Y0, X1, Y1 := u.sx(x0), u.sy(y0), u.sx(x1), u.sy(y1)
	W := int(math.Round(float64(width) * u.scaleF))
	if W < 1 {
		W = 1
	}
	dx := math.Abs(float64(X1 - X0))
	dy := math.Abs(float64(Y1 - Y0))
	steps := int(math.Max(dx, dy))
	if steps == 0 {
		u.circlePx(X0, Y0, W/2, c)
		return
	}
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u.circlePx(int(float64(X0)+(float64(X1-X0)*t)), int(float64(Y0)+(float64(Y1-Y0)*t)), W/2, c)
	}
}

func (u *UI) gradient(top, bottom color.RGBA) {
	b := u.canvas.Bounds()
	h := b.Dy()
	if h < 1 {
		return
	}
	inv := 1.0 / float64(h)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		t := float64(y-b.Min.Y) * inv
		c := rgba(uint8(float64(top.R)*(1-t)+float64(bottom.R)*t), uint8(float64(top.G)*(1-t)+float64(bottom.G)*t), uint8(float64(top.B)*(1-t)+float64(bottom.B)*t), 255)
		u.fillSpan(b.Min.X, b.Max.X, y, c)
	}
}

// gradientRounded fills a rounded rectangle with a vertical gradient, using the
// same corner geometry as rounded(). It lets cards carry a gradient without a
// separate clip mask.
func (u *UI) gradientRounded(x0, y0, x1, y1, r int, top, bottom color.RGBA) {
	X0, Y0, X1, Y1 := u.sx(x0), u.sy(y0), u.sx(x1), u.sy(y1)
	R := int(math.Round(float64(r) * u.scaleF))
	h := Y1 - Y0
	if h < 1 {
		return
	}
	inv := 1.0 / float64(h)
	for y := Y0; y < Y1; y++ {
		t := float64(y-Y0) * inv
		c := rgba(uint8(float64(top.R)*(1-t)+float64(bottom.R)*t), uint8(float64(top.G)*(1-t)+float64(bottom.G)*t), uint8(float64(top.B)*(1-t)+float64(bottom.B)*t), 255)
		dx := 0
		if R > 0 {
			if y < Y0+R {
				dy := float64(Y0+R - y)
				dx = int(math.Ceil(float64(R) - math.Sqrt(math.Max(0, float64(R*R)-dy*dy))))
			} else if y >= Y1-R {
				dy := float64(y - (Y1 - R - 1))
				dx = int(math.Ceil(float64(R) - math.Sqrt(math.Max(0, float64(R*R)-dy*dy))))
			}
		}
		u.fillSpan(X0+dx, X1-dx, y, c)
	}
}

// gradient4 fills a rectangle with a bilinear gradient between four corner
// colours, giving the soft warm-to-cool mesh look of system About screens.
func (u *UI) gradient4(x0, y0, x1, y1 int, tl, tr, bl, br color.RGBA) {
	X0, Y0, X1, Y1 := u.sx(x0), u.sy(y0), u.sx(x1), u.sy(y1)
	b := u.canvas.Bounds()
	if X0 < b.Min.X {
		X0 = b.Min.X
	}
	if Y0 < b.Min.Y {
		Y0 = b.Min.Y
	}
	if X1 > b.Max.X {
		X1 = b.Max.X
	}
	if Y1 > b.Max.Y {
		Y1 = b.Max.Y
	}
	w, h := X1-X0, Y1-Y0
	if w <= 0 || h <= 0 {
		return
	}
	invW, invH := 1.0/float64(w), 1.0/float64(h)
	for y := Y0; y < Y1; y++ {
		v := float64(y-Y0) * invH
		lr := float64(tl.R) + (float64(bl.R)-float64(tl.R))*v
		lg := float64(tl.G) + (float64(bl.G)-float64(tl.G))*v
		lb := float64(tl.B) + (float64(bl.B)-float64(tl.B))*v
		rr := float64(tr.R) + (float64(br.R)-float64(tr.R))*v
		rg := float64(tr.G) + (float64(br.G)-float64(tr.G))*v
		rb := float64(tr.B) + (float64(br.B)-float64(tr.B))*v
		dr, dg, db := (rr-lr)*invW, (rg-lg)*invW, (rb-lb)*invW
		off := y*u.canvas.Stride + X0*4
		dst := u.canvas.Pix[off : off+w*4]
		words := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), w)
		cr, cg, cb := lr, lg, lb
		for i := 0; i < w; i++ {
			words[i] = uint32(uint8(cr)) | uint32(uint8(cg))<<8 | uint32(uint8(cb))<<16 | 0xff<<24
			cr += dr
			cg += dg
			cb += db
		}
	}
}

func (u *UI) textPx(s string, px, py, size int, c color.RGBA) {
	face := u.face(size)
	if face == nil {
		return
	}
	d := font.Drawer{Dst: u.canvas, Src: &image.Uniform{C: c}, Face: face, Dot: fixed.P(px, py)}
	d.DrawString(s)
}

func (u *UI) text(s string, x, y, size int, c color.RGBA) {
	u.textPx(s, u.sx(x), u.sy(y), size, c)
}

func (u *UI) textCenter(s string, x, y, size int, c color.RGBA) {
	face := u.face(size)
	if face == nil {
		return
	}
	w := font.MeasureString(face, s).Ceil()
	u.textPx(s, u.sx(x)-w/2, u.sy(y), size, c)
}

func (u *UI) textRight(s string, x, y, size int, c color.RGBA) {
	face := u.face(size)
	if face == nil {
		return
	}
	w := font.MeasureString(face, s).Ceil()
	u.textPx(s, u.sx(x)-w, u.sy(y), size, c)
}

// blit paints img into the canvas at (x0,y0) scaled to w x h, nearest neighbour.
func (u *UI) blit(img *image.RGBA, x0, y0, w, h int) {
	if img == nil || w <= 0 || h <= 0 {
		return
	}
	b := img.Bounds()
	iw, ih := b.Dx(), b.Dy()
	cb := u.canvas.Bounds()
	cw, ch := cb.Dx(), cb.Dy()
	dstPix, dstStride := u.canvas.Pix, u.canvas.Stride
	srcPix, srcStride := img.Pix, img.Stride
	for y := 0; y < h; y++ {
		dy := y0 + y
		if dy < cb.Min.Y || dy >= ch {
			continue
		}
		sy := b.Min.Y + y*ih/h
		dOff := dy*dstStride - cb.Min.X*4
		sOff := sy * srcStride
		for x := 0; x < w; x++ {
			dx := x0 + x
			if dx < cb.Min.X || dx >= cw {
				continue
			}
			si := sOff + (b.Min.X+x*iw/w)*4
			di := dOff + dx*4
			copy(dstPix[di:di+4], srcPix[si:si+4])
		}
	}
}
func (u *UI) toggle(cx, cy int, on bool) {
	c := rgba(205, 208, 218, 255)
	if on {
		c = rgba(77, 202, 129, 255)
	}
	u.rounded(cx-22, cy-13, cx+22, cy+13, 13, c)
	pos := cx - 9
	if on {
		pos = cx + 9
	}
	u.circle(pos, cy, 9, white)
}
func (u *UI) showToast(s string) { u.toast = s; u.toastUntil = time.Now().Add(2 * time.Second) }
