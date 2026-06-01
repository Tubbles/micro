package config

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/Tubbles/tcell/v3"
)

// DefStyle is Micro's default style
var DefStyle tcell.Style = tcell.StyleDefault

// Colorscheme is the current colorscheme
var Colorscheme map[string]tcell.Style

// ActiveColorschemeName is the name of the colorscheme last loaded by
// InitColorscheme. Consumers that need to know whether a re-resolve
// would produce a different load (e.g. the focus-event re-detector)
// compare against this value.
var ActiveColorschemeName string

// ThemeWarningHook routes follow-system misconfiguration messages to
// the screen layer. config cannot import screen (circular), so main
// registers a hook that forwards to screen.TermMessage. Nil-safe.
var ThemeWarningHook func(msg string)

// warnedSlots remembers which "follow-system on but slot empty"
// warnings have been surfaced this session, keyed by the detected
// system theme. ResetEmptySlotWarning clears entries when the user
// populates a slot (see action.doSetGlobalOptionNative).
var warnedSlots = map[SystemTheme]bool{}

// SystemTheme is a coarse classification of the desktop's color-scheme
// preference. SystemThemeUnknown is the result both for desktops that
// expose no preference and for platforms where detection is not
// implemented.
type SystemTheme int

const (
	SystemThemeUnknown SystemTheme = iota
	SystemThemeDark
	SystemThemeLight
)

// DetectSystemTheme returns the desktop's reported color-scheme
// preference. It is a function variable so tests can stub it. The
// production implementation lives in systheme_linux.go (Linux) and
// systheme_other.go (everywhere else).
var DetectSystemTheme = detectSystemTheme

// ResolveEffectiveColorscheme decides which colorscheme micro should
// load, given the current values of the colorscheme, colorscheme.dark,
// colorscheme.light, and colorscheme.follow-system options. The
// returned source tag identifies which slot supplied the name:
//
//	"manual"   follow-system is off; the colorscheme option wins
//	"dark"     follow-system is on and the dark slot applied
//	"light"    follow-system is on and the light slot applied
//	"fallback" follow-system is on but the resolved slot was empty
//	           or the detector returned SystemThemeUnknown; the
//	           colorscheme option was used as a backstop
//
// Callers that already have a SystemTheme on hand (e.g. the startup
// loader, which also needs to diagnose empty-slot misconfigurations)
// should use ResolveEffectiveColorschemeFor instead to avoid an
// extra detector call.
func ResolveEffectiveColorscheme() (name string, source string) {
	return ResolveEffectiveColorschemeFor(DetectSystemTheme())
}

// ResolveEffectiveColorschemeFor is ResolveEffectiveColorscheme with
// the system theme injected by the caller. Keeping the detection
// outside the resolver makes the function purely a decision over its
// inputs, which simplifies testing and lets callers reuse a single
// detector result for both the decision and any follow-on diagnostic.
func ResolveEffectiveColorschemeFor(theme SystemTheme) (name string, source string) {
	manual, _ := GlobalSettings["colorscheme"].(string)
	follow, _ := GlobalSettings["colorscheme.follow-system"].(bool)
	if !follow {
		return manual, "manual"
	}
	dark, _ := GlobalSettings["colorscheme.dark"].(string)
	light, _ := GlobalSettings["colorscheme.light"].(string)
	switch theme {
	case SystemThemeDark:
		if dark != "" {
			return dark, "dark"
		}
	case SystemThemeLight:
		if light != "" {
			return light, "light"
		}
	}
	return manual, "fallback"
}

// GetColor takes in a syntax group and returns the colorscheme's style for that group
func GetColor(color string) tcell.Style {
	st := DefStyle
	if color == "" {
		return st
	}
	groups := strings.Split(color, ".")
	if len(groups) > 1 {
		curGroup := ""
		for i, g := range groups {
			if i != 0 {
				curGroup += "."
			}
			curGroup += g
			if style, ok := Colorscheme[curGroup]; ok {
				st = style
			}
		}
	} else if style, ok := Colorscheme[color]; ok {
		st = style
	} else {
		st = StringToStyle(color)
	}

	return st
}

// ColorschemeExists checks if a given colorscheme exists
func ColorschemeExists(colorschemeName string) bool {
	return FindRuntimeFile(RTColorscheme, colorschemeName) != nil
}

// InitColorscheme picks and initializes the colorscheme when micro
// starts. It consults ResolveEffectiveColorschemeFor so the
// colorscheme.follow-system switch takes effect at startup and on
// every subsequent > reload settings call.
func InitColorscheme() error {
	return InitColorschemeFor(DetectSystemTheme())
}

// InitColorschemeFor is InitColorscheme with the system theme injected
// by the caller. The 1-second theme poller in main runs detection in
// its own goroutine and reuses that result here, so the main goroutine
// does not pay the D-Bus latency a second time.
func InitColorschemeFor(theme SystemTheme) error {
	Colorscheme = make(map[string]tcell.Style)
	DefStyle = tcell.StyleDefault

	name, source := ResolveEffectiveColorschemeFor(theme)

	var parsedColorschemes []string
	c, err := LoadColorscheme(name, &parsedColorschemes)
	if err == nil {
		Colorscheme = c
		ActiveColorschemeName = name
	} else {
		// The colorscheme setting seems broken (maybe because we have not
		// validated it earlier, see comment in verifySetting()). Reset to the
		// hardcoded default and try once more.
		GlobalSettings["colorscheme"] = DefaultGlobalOnlySettings["colorscheme"]
		name = GlobalSettings["colorscheme"].(string)
		var parsed2 []string
		if c2, err2 := LoadColorscheme(name, &parsed2); err2 == nil {
			Colorscheme = c2
			ActiveColorschemeName = name
		}
	}

	if source == "fallback" {
		maybeWarnEmptyColorschemeSlot(theme)
	}
	return err
}

// LoadDefaultColorscheme loads the colorscheme named by the
// colorscheme option, without consulting the follow-system resolver.
// It is preserved for callers that explicitly want the manual slot.
func LoadDefaultColorscheme() (map[string]tcell.Style, error) {
	var parsedColorschemes []string
	return LoadColorscheme(GlobalSettings["colorscheme"].(string), &parsedColorschemes)
}

// maybeWarnEmptyColorschemeSlot fires the ThemeWarningHook at most
// once per session per detected system theme, when follow-system is
// on and the matching dark or light slot is empty. The detector
// reporting SystemThemeUnknown is not a misconfiguration and never
// triggers a warning.
func maybeWarnEmptyColorschemeSlot(theme SystemTheme) {
	if ThemeWarningHook == nil {
		return
	}
	follow, _ := GlobalSettings["colorscheme.follow-system"].(bool)
	if !follow {
		return
	}
	var slot, value string
	switch theme {
	case SystemThemeDark:
		slot = "colorscheme.dark"
		value, _ = GlobalSettings["colorscheme.dark"].(string)
	case SystemThemeLight:
		slot = "colorscheme.light"
		value, _ = GlobalSettings["colorscheme.light"].(string)
	default:
		return
	}
	if value != "" {
		return
	}
	if warnedSlots[theme] {
		return
	}
	warnedSlots[theme] = true
	manual, _ := GlobalSettings["colorscheme"].(string)
	ThemeWarningHook("colorscheme.follow-system is on but " + slot +
		" is empty; using colorscheme=" + manual + " instead")
}

// ResetEmptySlotWarning clears the once-per-session warning bit for
// the given theme so the loader will warn again if the slot is
// emptied a second time. Called from the set-time hook when the user
// assigns a non-empty value to a slot.
func ResetEmptySlotWarning(theme SystemTheme) {
	delete(warnedSlots, theme)
}

// LoadColorscheme loads the given colorscheme from a directory
func LoadColorscheme(colorschemeName string, parsedColorschemes *[]string) (map[string]tcell.Style, error) {
	c := make(map[string]tcell.Style)
	file := FindRuntimeFile(RTColorscheme, colorschemeName)
	if file == nil {
		return c, errors.New(colorschemeName + " is not a valid colorscheme")
	}
	if data, err := file.Data(); err != nil {
		return c, errors.New("Error loading colorscheme: " + err.Error())
	} else {
		var err error
		c, err = ParseColorscheme(file.Name(), string(data), parsedColorschemes)
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

// ParseColorscheme parses the text definition for a colorscheme and returns the corresponding object
// Colorschemes are made up of color-link statements linking a color group to a list of colors
// For example, color-link keyword (blue,red) makes all keywords have a blue foreground and
// red background
func ParseColorscheme(name string, text string, parsedColorschemes *[]string) (map[string]tcell.Style, error) {
	var err error
	colorParser := regexp.MustCompile(`color-link\s+(\S*)\s+"(.*)"`)
	includeParser := regexp.MustCompile(`include\s+"(.*)"`)
	lines := strings.Split(text, "\n")
	c := make(map[string]tcell.Style)

	if parsedColorschemes != nil {
		*parsedColorschemes = append(*parsedColorschemes, name)
	}

lineLoop:
	for _, line := range lines {
		if strings.TrimSpace(line) == "" ||
			strings.TrimSpace(line)[0] == '#' {
			// Ignore this line
			continue
		}

		matches := includeParser.FindSubmatch([]byte(line))
		if len(matches) == 2 {
			// support includes only in case parsedColorschemes are given
			if parsedColorschemes != nil {
				include := string(matches[1])
				for _, name := range *parsedColorschemes {
					// check for circular includes...
					if name == include {
						// ...and prevent them
						continue lineLoop
					}
				}
				includeScheme, err := LoadColorscheme(include, parsedColorschemes)
				if err != nil {
					return c, err
				}
				for k, v := range includeScheme {
					c[k] = v
				}
			}
			continue
		}

		matches = colorParser.FindSubmatch([]byte(line))
		if len(matches) == 3 {
			link := string(matches[1])
			colors := string(matches[2])

			style := StringToStyle(colors)
			c[link] = style

			if link == "default" {
				DefStyle = style
			}
		} else {
			err = errors.New("Color-link statement is not valid: " + line)
		}
	}

	return c, err
}

// StringToStyle returns a style from a string
// The strings must be in the format "extra foregroundcolor,backgroundcolor"
// The 'extra' can be bold, reverse, italic or underline
func StringToStyle(str string) tcell.Style {
	var fg, bg string
	spaceSplit := strings.Split(str, " ")
	split := strings.Split(spaceSplit[len(spaceSplit)-1], ",")
	if len(split) > 1 {
		fg, bg = split[0], split[1]
	} else {
		fg = split[0]
	}
	fg = strings.TrimSpace(fg)
	bg = strings.TrimSpace(bg)

	var fgColor, bgColor tcell.Color
	var ok bool
	if fg == "" || fg == "default" {
		fgColor = DefStyle.GetForeground()
	} else {
		fgColor, ok = StringToColor(fg)
		if !ok {
			fgColor = DefStyle.GetForeground()
		}
	}
	if bg == "" || bg == "default" {
		bgColor = DefStyle.GetBackground()
	} else {
		bgColor, ok = StringToColor(bg)
		if !ok {
			bgColor = DefStyle.GetBackground()
		}
	}

	style := DefStyle.Foreground(fgColor).Background(bgColor)
	if strings.Contains(str, "bold") {
		style = style.Bold(true)
	}
	if strings.Contains(str, "blink") {
		style = style.Blink(true)
	}
	if strings.Contains(str, "dim") {
		style = style.Dim(true)
	}
	if strings.Contains(str, "italic") {
		style = style.Italic(true)
	}
	if strings.Contains(str, "reverse") {
		style = style.Reverse(true)
	}
	if strings.Contains(str, "strikethrough") {
		style = style.StrikeThrough(true)
	}
	if strings.Contains(str, "underline") {
		style = style.Underline(true)
	}
	return style
}

// StringToColor returns a tcell color from a string representation of a color
// We accept either bright... or light... to mean the brighter version of a color
func StringToColor(str string) (tcell.Color, bool) {
	switch str {
	case "black":
		return tcell.ColorBlack, true
	case "red":
		return tcell.ColorMaroon, true
	case "green":
		return tcell.ColorGreen, true
	case "yellow":
		return tcell.ColorOlive, true
	case "blue":
		return tcell.ColorNavy, true
	case "magenta":
		return tcell.ColorPurple, true
	case "cyan":
		return tcell.ColorTeal, true
	case "white":
		return tcell.ColorSilver, true
	case "brightblack", "lightblack":
		return tcell.ColorGray, true
	case "brightred", "lightred":
		return tcell.ColorRed, true
	case "brightgreen", "lightgreen":
		return tcell.ColorLime, true
	case "brightyellow", "lightyellow":
		return tcell.ColorYellow, true
	case "brightblue", "lightblue":
		return tcell.ColorBlue, true
	case "brightmagenta", "lightmagenta":
		return tcell.ColorFuchsia, true
	case "brightcyan", "lightcyan":
		return tcell.ColorAqua, true
	case "brightwhite", "lightwhite":
		return tcell.ColorWhite, true
	case "default":
		return tcell.ColorDefault, true
	default:
		// Check if this is a 256 color
		if num, err := strconv.Atoi(str); err == nil {
			return GetColor256(num), true
		}
		// Check if this is a truecolor hex value
		if len(str) == 7 && str[0] == '#' {
			return tcell.GetColor(str), true
		}
		return tcell.ColorDefault, false
	}
}

// GetColor256 returns the tcell color for a number between 0 and 255
func GetColor256(color int) tcell.Color {
	if color == 0 {
		return tcell.ColorDefault
	}
	return tcell.PaletteColor(color)
}
