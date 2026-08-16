package main

import (
	stderrors "errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Tubbles/tcell/v3"
	"github.com/go-errors/errors"
	isatty "github.com/mattn/go-isatty"
	"github.com/micro-editor/micro/v2/internal/action"
	"github.com/micro-editor/micro/v2/internal/buffer"
	"github.com/micro-editor/micro/v2/internal/clipboard"
	"github.com/micro-editor/micro/v2/internal/config"
	"github.com/micro-editor/micro/v2/internal/lsp"
	"github.com/micro-editor/micro/v2/internal/screen"
	"github.com/micro-editor/micro/v2/internal/shell"
	"github.com/micro-editor/micro/v2/internal/util"
	"github.com/micro-editor/micro/v2/internal/widget"
	lua "github.com/yuin/gopher-lua"
)

// multiStringFlag is a flag.Value that accumulates multiple values.
type multiStringFlag []string

func (f *multiStringFlag) String() string { return "" }
func (f *multiStringFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

var (
	// Command line flags
	flagVersion   = flag.Bool("version", false, "Show the version number and information")
	flagConfigDir = flag.String("config-dir", "", "Specify a custom location for the configuration directory")
	flagOptions   = flag.Bool("options", false, "Show all option help")
	flagDebug     = flag.Bool("debug", false, "Enable debug mode (prints debug info to ./log.txt)")
	flagProfile   = flag.Bool("profile", false, "Enable CPU profiling (writes profile info to ./micro.prof)")
	flagPlugin    = flag.String("plugin", "", "Plugin command")
	flagClean     = flag.Bool("clean", false, "Clean configuration directory")
	flagExec      multiStringFlag
	optionFlags   map[string]*string

	sighup chan os.Signal

	timerChan chan func()

	// themePollChan carries the latest detected system color-scheme
	// preference from the 1-second poller goroutine to the main loop.
	// Buffered length 1 so the poller can drop stale samples instead of
	// blocking when the main loop is busy.
	themePollChan = make(chan config.SystemTheme, 1)

	// posFlagr and searchFlagr recognize the +LINE[:COL] and +/REGEX
	// CLI arguments. Shared by LoadInput and workspaceDirArg, which
	// both need to skip these when looking for the file/dir
	// arguments.
	posFlagr    = regexp.MustCompile(`^\+(\d+)(?::(\d+))?$`)
	searchFlagr = regexp.MustCompile(`^\+\/(.+)$`)
)

func InitFlags() {
	// Note: keep this in sync with the man page in assets/packaging/micro.1
	flag.Usage = func() {
		fmt.Println("Usage: micro [OPTION]... [FILE]... [+LINE[:COL]] [+/REGEX]")
		fmt.Println("       micro [OPTION]... [FILE[:LINE[:COL]]]...  (only if the `parsecursor` option is enabled)")
		fmt.Println("       micro [OPTION]... DIR")
		fmt.Println("    \tOpen DIR as a dir-backed workspace (see `> help workspaces`).")
		fmt.Println("    \tDIR must be the only positional argument.")
		fmt.Println("-clean")
		fmt.Println("    \tClean the configuration directory and exit")
		fmt.Println("-config-dir dir")
		fmt.Println("    \tSpecify a custom location for the configuration directory")
		fmt.Println("FILE:LINE[:COL] (only if the `parsecursor` option is enabled)")
		fmt.Println("FILE +LINE[:COL]")
		fmt.Println("    \tSpecify a line and column to start the cursor at when opening a buffer")
		fmt.Println("+/REGEX")
		fmt.Println("    \tSpecify a regex to search for when opening a buffer")
		fmt.Println("-options")
		fmt.Println("    \tShow all options help and exit")
		fmt.Println("-debug")
		fmt.Println("    \tEnable debug mode (enables logging to ./log.txt)")
		fmt.Println("-profile")
		fmt.Println("    \tEnable CPU profiling (writes profile info to ./micro.prof")
		fmt.Println("    \tso it can be analyzed later with \"go tool pprof micro.prof\")")
		fmt.Println("-version")
		fmt.Println("    \tShow the version number and information and exit")
		fmt.Println("-exec command")
		fmt.Println("    \tRun a command after the editor initializes (may be repeated)")

		fmt.Print("\nMicro's plugins can be managed at the command line with the following commands.\n")
		fmt.Println("-plugin install [PLUGIN]...")
		fmt.Println("    \tInstall plugin(s)")
		fmt.Println("-plugin remove [PLUGIN]...")
		fmt.Println("    \tRemove plugin(s)")
		fmt.Println("-plugin update [PLUGIN]...")
		fmt.Println("    \tUpdate plugin(s) (if no argument is given, updates all plugins)")
		fmt.Println("-plugin search [PLUGIN]...")
		fmt.Println("    \tSearch for a plugin")
		fmt.Println("-plugin list")
		fmt.Println("    \tList installed plugins")
		fmt.Println("-plugin available")
		fmt.Println("    \tList available plugins")

		fmt.Print("\nMicro's options can also be set via command line arguments for quick\nadjustments. For real configuration, please use the settings.json\nfile (see 'help options').\n\n")
		fmt.Println("-<option> value")
		fmt.Println("    \tSet `option` to `value` for this session")
		fmt.Println("    \tFor example: `micro -syntax off file.c`")
		fmt.Println("\nUse `micro -options` to see the full list of configuration options")
	}

	optionFlags = make(map[string]*string)

	for k, v := range config.DefaultAllSettings() {
		optionFlags[k] = flag.String(k, "", fmt.Sprintf("The %s option. Default value: '%v'.", k, v))
	}
	flag.Var(&flagExec, "exec", "Run a command after the editor initializes (may be repeated)")

	flag.Parse()

	if *flagVersion {
		// If -version was passed
		fmt.Println("Version:", util.Version)
		fmt.Println("Commit hash:", util.CommitHash)
		fmt.Println("Compiled on", util.CompileDate)
		exit(0)
	}

	if *flagOptions {
		// If -options was passed
		var keys []string
		m := config.DefaultAllSettings()
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := m[k]
			fmt.Printf("-%s value\n", k)
			fmt.Printf("    \tDefault value: '%v'\n", v)
		}
		exit(0)
	}

	if util.Debug == "OFF" && *flagDebug {
		util.Debug = "ON"
	}
}

// DoPluginFlags parses and executes any flags that require LoadAllPlugins (-plugin and -clean)
func DoPluginFlags() {
	if *flagClean || *flagPlugin != "" {
		config.LoadAllPlugins()

		if *flagPlugin != "" {
			args := flag.Args()

			config.PluginCommand(os.Stdout, *flagPlugin, args)
		} else if *flagClean {
			CleanConfig()
		}

		exit(0)
	}
}

// LoadInput determines which files should be loaded into buffers
// based on the input stored in flag.Args()
func LoadInput(args []string) []*buffer.Buffer {
	// There are a number of ways micro should start given its input

	// 1. If it is given a files in flag.Args(), it should open those

	// 2. If there is no input file and the input is not a terminal, that means
	// something is being piped in and the stdin should be opened in an
	// empty buffer

	// 3. If there is no input file and the input is a terminal, an empty buffer
	// should be opened

	buffers := make([]*buffer.Buffer, 0, len(args))

	files := make([]string, 0, len(args))

	flagStartPos := buffer.Loc{-1, -1}
	posIndex := -1

	searchText := ""
	searchIndex := -1

	for i, a := range args {
		posMatch := posFlagr.FindStringSubmatch(a)
		if len(posMatch) == 3 && posMatch[2] != "" {
			line, err := strconv.Atoi(posMatch[1])
			if err != nil {
				screen.TermMessage(err)
				continue
			}
			col, err := strconv.Atoi(posMatch[2])
			if err != nil {
				screen.TermMessage(err)
				continue
			}
			flagStartPos = buffer.Loc{col - 1, line - 1}
			posIndex = i
		} else if len(posMatch) == 3 && posMatch[2] == "" {
			line, err := strconv.Atoi(posMatch[1])
			if err != nil {
				screen.TermMessage(err)
				continue
			}
			flagStartPos = buffer.Loc{0, line - 1}
			posIndex = i
		} else {
			searchMatch := searchFlagr.FindStringSubmatch(a)
			if len(searchMatch) == 2 {
				searchText = searchMatch[1]
				searchIndex = i
			} else {
				files = append(files, a)
			}
		}
	}

	command := buffer.Command{
		StartCursor:      flagStartPos,
		SearchRegex:      searchText,
		SearchAfterStart: searchIndex > posIndex,
	}

	if len(files) > 0 {
		// Option 1
		// We go through each file and load it
		for i := 0; i < len(files); i++ {
			buf, err := buffer.NewBufferFromFileWithCommand(files[i], buffer.BTDefault, command)
			if err != nil {
				screen.TermMessage(err)
				continue
			}
			// If the file didn't exist, input will be empty, and we'll open an empty buffer
			buffers = append(buffers, buf)
		}
	} else {
		btype := buffer.BTDefault
		if !isatty.IsTerminal(os.Stdout.Fd()) {
			btype = buffer.BTStdout
		}

		if !isatty.IsTerminal(os.Stdin.Fd()) {
			// Option 2
			// The input is not a terminal, so something is being piped in
			// and we should read from stdin
			input, err := io.ReadAll(os.Stdin)
			if err != nil {
				screen.TermMessage("Error reading from stdin: ", err)
				input = []byte{}
			}
			buffers = append(buffers, buffer.NewBufferFromStringWithCommand(string(input), "", btype, command))
		} else {
			// Option 3, just open an empty buffer
			buffers = append(buffers, buffer.NewBufferFromStringWithCommand("", "", btype, command))
		}
	}

	return buffers
}

// nonFlagArgs strips the +LINE[:COL] and +/REGEX flags LoadInput
// recognizes (posFlagr, searchFlagr) from args, leaving only the
// positional file/dir arguments. Shared by workspaceDirArg (which
// dir-filters the result) and main's scratch-workspace restore check
// (D-55): restoring the persistent scratch session only makes sense
// when nothing remains, matching LoadInput's own "no input file"
// branch.
func nonFlagArgs(args []string) []string {
	var files []string
	for _, a := range args {
		if posFlagr.MatchString(a) || searchFlagr.MatchString(a) {
			continue
		}
		files = append(files, a)
	}
	return files
}

// workspaceDirArg inspects args the same way LoadInput does (skipping
// +LINE[:COL] and +/REGEX flags) to decide whether this invocation
// is `micro DIR`, opening a dir-backed workspace (D-52). A single
// directory argument returns that path with a nil error; no
// directory at all returns "" with a nil error, so LoadInput handles
// it exactly as before. Mixing a directory with file arguments (or
// passing more than one directory) is a usage error, returned rather
// than reported directly so the caller can decide how to surface it
// before the screen is up.
func workspaceDirArg(args []string) (dir string, err error) {
	files := nonFlagArgs(args)

	var dirs []string
	for _, f := range files {
		if info, statErr := os.Stat(f); statErr == nil && info.IsDir() {
			dirs = append(dirs, f)
		}
	}

	if len(dirs) == 0 {
		return "", nil
	}
	if len(dirs) == 1 && len(files) == 1 {
		return dirs[0], nil
	}
	return "", fmt.Errorf("micro: a directory argument must be the only argument: %s", strings.Join(files, " "))
}

func checkBackup(name string) error {
	target := filepath.Join(config.ConfigDir, name)
	backup := target + util.BackupSuffix
	if info, err := os.Stat(backup); err == nil {
		input, err := os.ReadFile(backup)
		if err == nil {
			t := info.ModTime()
			msg := fmt.Sprintf(buffer.BackupMsg, target, t.Format("Mon Jan _2 at 15:04, 2006"), backup)
			choice := screen.TermPrompt(msg, []string{"r", "i", "a", "recover", "ignore", "abort"}, true)

			if choice%3 == 0 {
				// recover
				err := os.WriteFile(target, input, util.FileMode)
				if err != nil {
					return err
				}
				return os.Remove(backup)
			} else if choice%3 == 1 {
				// delete
				return os.Remove(backup)
			} else if choice%3 == 2 {
				// abort
				return errors.New("Aborted")
			}
		}
	}
	return nil
}

func exit(rc int) {
	// Covers the sighup/Sigterm/EOF paths below, which exit directly
	// without going through QuitAll/ForceQuit, plus panics: without
	// this, a crash-adjacent exit would silently lose the active
	// dir-backed workspace's layout (D-53). QuitAll and ForceQuit's
	// exit branch call this too, for the normal quit path.
	action.SaveActiveWorkspace()

	// Release the persistent scratch workspace's lock, if this
	// instance holds it, so a later instance can claim it outright
	// instead of having to wait for the dead-pid steal path (D-55).
	// A no-op for an ephemeral instance, which never claimed it.
	action.ReleaseScratchLockIfPersisting()

	err := config.RunPluginFn("deinit")
	if err != nil {
		screen.TermMessage(err)
	}

	for _, b := range buffer.OpenBuffers {
		if !b.Modified() {
			b.Fini()
		}
	}

	if screen.Screen != nil {
		screen.Screen.Fini()
	}

	os.Exit(rc)
}

func main() {
	defer func() {
		if util.Stdout.Len() > 0 {
			fmt.Fprint(os.Stdout, util.Stdout.String())
		}
		exit(0)
	}()

	var err error

	InitFlags()

	if *flagProfile {
		f, err := os.Create("micro.prof")
		if err != nil {
			log.Fatal("error creating CPU profile: ", err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			log.Fatal("error starting CPU profile: ", err)
		}
		defer pprof.StopCPUProfile()
	}

	InitLog()

	err = config.InitConfigDir(*flagConfigDir)
	if err != nil {
		screen.TermMessage(err)
	}

	config.InitRuntimeFiles(true)
	config.InitPlugins()

	err = checkBackup("settings.json")
	if err != nil {
		screen.TermMessage(err)
		exit(1)
	}
	err = checkBackup("settings.local.json")
	if err != nil {
		screen.TermMessage(err)
		exit(1)
	}

	err = config.ReadSettings()
	if err != nil {
		screen.TermMessage(err)
	}
	err = config.ReadLocalSettings()
	if err != nil {
		screen.TermMessage(err)
	}
	err = config.InitGlobalSettings()
	if err != nil {
		screen.TermMessage(err)
	}

	// flag options
	for k, v := range optionFlags {
		if *v != "" {
			nativeValue, err := config.GetNativeValue(k, *v)
			if err != nil {
				screen.TermMessage(err)
				continue
			}
			if err = config.OptionIsValid(k, nativeValue); err != nil {
				screen.TermMessage(err)
				continue
			}
			config.GlobalSettings[k] = nativeValue
			config.VolatileSettings[k] = true
		}
	}

	DoPluginFlags()

	err = screen.Init()
	if err != nil {
		fmt.Println(err)
		fmt.Println("Fatal: Micro could not initialize a Screen.")
		exit(1)
	}

	util.Sigterm = make(chan os.Signal, 1)
	sighup = make(chan os.Signal, 1)
	signal.Notify(util.Sigterm, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGABRT)
	signal.Notify(sighup, syscall.SIGHUP)

	m := clipboard.SetMethod(config.GetGlobalOption("clipboard").(string))
	clipErr := clipboard.Initialize(m)

	defer func() {
		if err := recover(); err != nil {
			if e, ok := err.(*lua.ApiError); ok {
				fmt.Println("Lua API error:", e)
			} else {
				fmt.Println("Micro encountered an error:", errors.Wrap(err, 2).ErrorStack(), "\nIf you can reproduce this error, please report it at https://github.com/micro-editor/micro/issues")
			}
			// immediately backup all buffers with unsaved changes
			for _, b := range buffer.OpenBuffers {
				if b.Modified() {
					b.Backup()
				}
			}
			exit(1)
		}
	}()

	err = config.LoadAllPlugins()
	if err != nil {
		screen.TermMessage(err)
	}

	err = checkBackup("bindings.json")
	if err != nil {
		screen.TermMessage(err)
		exit(1)
	}
	err = checkBackup("bindings.local.json")
	if err != nil {
		screen.TermMessage(err)
		exit(1)
	}

	action.InitBindings()
	action.InitCommands()

	timerChan = make(chan func())

	err = config.RunPluginFn("preinit")
	if err != nil {
		screen.TermMessage(err)
	}

	action.InitGlobals()
	buffer.SetMessager(action.InfoBar)
	args := flag.Args()

	dirArg, dirErr := workspaceDirArg(args)
	if dirErr != nil {
		screen.Screen.Fini()
		fmt.Println(dirErr)
		exit(1)
	}

	// No dir-backed workspace is active yet at this point (dirArg, if
	// any, has not been opened). Start with the workspace settings
	// layers explicitly empty rather than relying on their nil zero
	// value, matching ReadSettings/ReadLocalSettings's own pattern.
	config.ClearWorkspaceSettings()

	if dirArg != "" {
		// `micro DIR`: open DIR as a dir-backed workspace instead of
		// the usual file/stdin/empty-buffer input handling (D-52).
		if err := action.OpenDirWorkspaceAtStartup(dirArg); err != nil {
			screen.TermMessage(err)
		}
	} else {
		// No dir-backed workspace: this session is the scratch
		// workspace (D-52). Claim its single-instance persistence
		// lock before anything might try to save it (D-55).
		if _, err := action.ClaimScratchLockAtStartup(); err != nil {
			screen.TermMessage(err)
		}

		restored := false
		if action.ScratchIsPersisting() && len(nonFlagArgs(args)) == 0 && isatty.IsTerminal(os.Stdin.Fd()) {
			// Bare `micro`, no file/stdin argument, AND this instance
			// owns the scratch lock: the only shape of invocation that
			// restores the persistent scratch workspace's previous
			// session instead of LoadInput's usual empty buffer. An
			// ephemeral instance (another micro already holds the lock)
			// starts blank so it never shows or clobbers the owner's
			// session (D-55).
			var restoreErr error
			restored, restoreErr = action.RestoreScratchWorkspaceAtStartup()
			if restoreErr != nil {
				screen.TermMessage(restoreErr)
			}
		}

		if !restored {
			b := LoadInput(args)

			if len(b) == 0 {
				// No buffers to open
				screen.Screen.Fini()
				runtime.Goexit()
			}

			action.InitTabs(b)
		}
	}

	err = config.RunPluginFn("init")
	if err != nil {
		screen.TermMessage(err)
	}

	err = config.RunPluginFn("postinit")
	if err != nil {
		screen.TermMessage(err)
	}

	config.ThemeWarningHook = func(msg string) { screen.TermMessage(msg) }
	err = config.InitColorscheme()
	if err != nil {
		screen.TermMessage(err)
	}
	startThemePoller()

	if clipErr != nil {
		log.Println(clipErr, " or change 'clipboard' option")
	}

	config.StartAutoSave()
	if a := config.GetGlobalOption("autosave").(float64); a > 0 {
		config.SetAutoTime(a)
	}

	// screen.Events is populated by screen.Init() with the tcell v3
	// EventQ() channel; the former manual PollEvent goroutine is
	// no longer needed (tcell v3 drives its own reader loop).

	// clear the drawchan so we don't redraw excessively
	// if someone requested a redraw before we started displaying
	for len(screen.DrawChan()) > 0 {
		<-screen.DrawChan()
	}

	// wait for initial resize event
	select {
	case event := <-screen.Events:
		action.Tabs.HandleEvent(event)
	case <-time.After(10 * time.Millisecond):
		// time out after 10ms
	}

	for _, cmd := range flagExec {
		action.MainTab().CurPane().HandleCommand(cmd)
	}

	for {
		DoEvent()
	}
}

// DoEvent runs the main action loop of the editor
func DoEvent() {
	var event tcell.Event

	// Display everything
	screen.Screen.Fill(' ', config.DefStyle)
	screen.Screen.HideCursor()
	action.Tabs.Display()
	for _, ep := range action.MainTab().Panes {
		ep.Display()
	}
	action.MainTab().Display()
	action.InfoBar.Display()
	widget.Display()
	screen.Screen.Show()

	// Check for new events
	select {
	case f := <-shell.Jobs:
		// If a new job has finished while running in the background we should execute the callback
		f.Function(f.Output, f.Args)
	case f := <-lsp.Events:
		// lsp posts effects (initialize results, RPC callbacks, ...) here
		// so they run on the main goroutine, exactly like shell.Jobs.
		f()
	case <-config.Autosave:
		for _, b := range buffer.OpenBuffers {
			b.AutoSave()
		}
	case <-shell.CloseTerms:
		action.Tabs.CloseTerms()
	case theme := <-themePollChan:
		reapplySystemColorschemeFor(theme)
	case event = <-screen.Events:
	case <-screen.DrawChan():
		for len(screen.DrawChan()) > 0 {
			<-screen.DrawChan()
		}
	case f := <-timerChan:
		f()
	case <-sighup:
		exit(0)
	case <-util.Sigterm:
		exit(0)
	}

	if e, ok := event.(*tcell.EventError); ok {
		log.Println("tcell event error: ", e.Error())

		if stderrors.Is(e, io.EOF) {
			// shutdown due to terminal closing/becoming inaccessible
			exit(0)
		}
		return
	}

	if event != nil {
		_, resize := event.(*tcell.EventResize)
		if focus, ok := event.(*tcell.EventFocus); ok && focus.Focused {
			reapplySystemColorscheme()
		}
		if resize {
			action.InfoBar.HandleEvent(event)
			action.Tabs.HandleEvent(event)
		} else if widget.HandleEvent(event) {
			// consumed by an active overlay widget
		} else if action.InfoBar.HasPrompt {
			action.InfoBar.HandleEvent(event)
		} else {
			action.Tabs.HandleEvent(event)
		}
	}

	err := config.RunPluginFn("onAnyEvent")
	if err != nil {
		screen.TermMessage(err)
	}
}

// reapplySystemColorscheme is the focus-event entry into the system
// theme re-application path. The focus handler does not have a
// pre-detected theme, so we detect here and forward.
func reapplySystemColorscheme() {
	reapplySystemColorschemeFor(config.DetectSystemTheme())
}

// reapplySystemColorschemeFor re-runs the follow-system resolver with
// the given theme and reloads the colorscheme only when the resolved
// name has actually changed since the last load. The short-circuit on
// the name match is what keeps the 1-second poller and per-focus
// trigger cheap: the expensive operations (LoadColorscheme +
// UpdateRules) only run when the visible colorscheme would change.
func reapplySystemColorschemeFor(theme config.SystemTheme) {
	name, _ := config.ResolveEffectiveColorschemeFor(theme)
	if name == config.ActiveColorschemeName {
		return
	}
	if err := config.InitColorschemeFor(theme); err != nil {
		screen.TermMessage(err)
		return
	}
	for _, b := range buffer.OpenBuffers {
		b.UpdateRules()
	}
}

// startThemePoller launches the goroutine that probes the desktop's
// color-scheme preference on a 1-second cadence and forwards the
// result to the main loop. The detection happens off the main
// goroutine, so the up-to-500ms D-Bus timeout never blocks editor
// input. When follow-system is off the main loop's short-circuit
// makes the polling effectively a no-op; the poll itself is still
// cheap, so we keep it unconditional rather than threading the
// option's on/off state across goroutines.
func startThemePoller() {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for range ticker.C {
			theme := config.DetectSystemTheme()
			select {
			case themePollChan <- theme:
			default:
				// Main loop hasn't drained the previous sample yet; drop
				// this one. Theme changes are sticky, so a later tick will
				// re-deliver the same value.
			}
		}
	}()
}
