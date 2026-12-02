package action

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Tubbles/tcell/v3"
	lua "github.com/yuin/gopher-lua"

	"github.com/micro-editor/micro/v2/internal/config"
	ulua "github.com/micro-editor/micro/v2/internal/lua"
	"github.com/micro-editor/micro/v2/internal/screen"
	"github.com/micro-editor/micro/v2/internal/widget"
)

// useMockScreen gives the test the settings and the screen that
// widgetOverlayRect reads. Other tests in this package expect
// screen.Screen to be nil and may set their own settings, so the screen
// is put back afterwards and existing settings are left alone.
func useMockScreen(t *testing.T) {
	if config.GlobalSettings == nil {
		if err := config.InitGlobalSettings(); err != nil {
			t.Fatal(err)
		}
	}
	previous := screen.Screen
	if _, err := screen.InitMockScreen(); err != nil {
		t.Fatal(err)
	}
	mock := screen.Screen
	t.Cleanup(func() {
		mock.Fini()
		screen.Screen = previous
	})
}

// newPickerLuaState installs a fresh ulua.L that has micro.OpenPicker
// and a pickerActive() probe, so the tests drive the function the way a
// plugin would.
func newPickerLuaState(t *testing.T) *lua.LState {
	// Registered first so its cleanup runs last: closing a query picker
	// below still touches the screen.
	useMockScreen(t)
	L := lua.NewState()
	micro := L.NewTable()
	L.SetField(micro, "OpenPicker", L.NewFunction(LuaOpenPicker))
	L.SetGlobal("micro", micro)
	L.SetGlobal("pickerActive", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LBool(widget.Active() != nil))
		return 1
	}))
	previous := ulua.L
	ulua.L = L
	t.Cleanup(func() {
		// Closing first, while L is still open, lets a test's onClose run.
		widget.CloseActive()
		ulua.L = previous
		L.Close()
	})
	return L
}

func runLua(t *testing.T, L *lua.LState, source string) {
	t.Helper()
	if err := L.DoString(source); err != nil {
		t.Fatalf("lua: %v", err)
	}
}

func pressKey(key tcell.Key) {
	widget.HandleEvent(tcell.NewEventKey(key, "", tcell.ModNone))
}

func TestLuaPickerSpecItems(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `options = {
		title = "Books",
		hint = "<Enter> open",
		items = {"plain row", {label = "row", aux = "right"}},
	}`)
	spec, err := luaPickerSpecFromTable(L.GetGlobal("options").(*lua.LTable))
	if err != nil {
		t.Fatal(err)
	}
	want := []widget.PickerItem{{Label: "plain row"}, {Label: "row", Aux: "right"}}
	if !reflect.DeepEqual(spec.items, want) {
		t.Errorf("items = %v, want %v", spec.items, want)
	}
	if spec.title != "Books" || spec.hint != "<Enter> open" {
		t.Errorf("title, hint = %q, %q", spec.title, spec.hint)
	}
	if !spec.query {
		t.Error("query defaults to false, want true")
	}
}

func TestLuaPickerSpecQueryOff(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `options = {items = {}, query = false}`)
	spec, err := luaPickerSpecFromTable(L.GetGlobal("options").(*lua.LTable))
	if err != nil {
		t.Fatal(err)
	}
	if spec.query {
		t.Error("query = true, want false")
	}
}

func TestLuaPickerEnterPassesOneBasedIndex(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `micro.OpenPicker({
		items = {"a", {label = "b", aux = "x"}, "c"},
		onSelect = function(index) selected = index end,
	})`)
	pressKey(tcell.KeyDown)
	pressKey(tcell.KeyEnter)
	if got := L.GetGlobal("selected"); got != lua.LNumber(2) {
		t.Errorf("selected = %v, want 2", got)
	}
}

func TestLuaPickerClosedBeforeOnSelect(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `micro.OpenPicker({
		items = {"a"},
		onSelect = function() activeInOnSelect = pickerActive() end,
	})`)
	pressKey(tcell.KeyEnter)
	if got := L.GetGlobal("activeInOnSelect"); got != lua.LFalse {
		t.Errorf("picker active inside onSelect = %v, want false", got)
	}
	if widget.Active() != nil {
		t.Error("picker still active after selection")
	}
}

func TestLuaPickerOnSelectOpensAnotherPicker(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `micro.OpenPicker({
		items = {"first"},
		onSelect = function()
			micro.OpenPicker({
				items = {"x", "y"},
				onSelect = function(index) secondSelected = index end,
			})
		end,
		onClose = function() firstClosed = true end,
	})`)
	first := widget.Active()
	pressKey(tcell.KeyEnter)
	second := widget.Active()
	if second == nil || second == first {
		t.Fatalf("active widget after onSelect = %v, want the second picker", second)
	}
	pressKey(tcell.KeyDown)
	pressKey(tcell.KeyEnter)
	if got := L.GetGlobal("secondSelected"); got != lua.LNumber(2) {
		t.Errorf("second picker selected = %v, want 2", got)
	}
	if got := L.GetGlobal("firstClosed"); got != lua.LNil {
		t.Errorf("first onClose fired after its selection")
	}
}

func TestLuaPickerEscFiresOnClose(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `micro.OpenPicker({
		items = {"a"},
		onSelect = function() selected = true end,
		onClose = function() closed = true end,
	})`)
	pressKey(tcell.KeyEsc)
	if got := L.GetGlobal("closed"); got != lua.LTrue {
		t.Errorf("closed = %v, want true", got)
	}
	if got := L.GetGlobal("selected"); got != lua.LNil {
		t.Errorf("selected = %v, want nil", got)
	}
	if widget.Active() != nil {
		t.Error("picker still active after Esc")
	}
}

func TestLuaPickerSelectSkipsOnClose(t *testing.T) {
	L := newPickerLuaState(t)
	runLua(t, L, `micro.OpenPicker({
		items = {"a"},
		onSelect = function() selected = true end,
		onClose = function() closed = true end,
	})`)
	pressKey(tcell.KeyEnter)
	if got := L.GetGlobal("selected"); got != lua.LTrue {
		t.Errorf("selected = %v, want true", got)
	}
	if got := L.GetGlobal("closed"); got != lua.LNil {
		t.Errorf("onClose fired after a selection")
	}
}

func TestLuaOpenPickerBadArguments(t *testing.T) {
	cases := []struct {
		call string
		want string
	}{
		{`micro.OpenPicker()`, "table expected, got nil"},
		{`micro.OpenPicker("rows")`, "table expected, got string"},
		{`micro.OpenPicker({})`, "items is required"},
		{`micro.OpenPicker({items = "rows"})`, "items: array expected, got string"},
		{`micro.OpenPicker({items = {a = "x"}})`, "items: array expected, got a table with holes"},
		{`micro.OpenPicker({items = {"a", nil, "c"}})`, "items: array expected, got a table with holes"},
		{`micro.OpenPicker({items = {"a", 2}})`, "items[2]: string or table expected, got number"},
		{`micro.OpenPicker({items = {{aux = "x"}}})`, "items[1]: label: string expected, got nil"},
		{`micro.OpenPicker({items = {{label = 1}}})`, "items[1]: label: string expected, got number"},
		{`micro.OpenPicker({items = {{label = "a", aux = 1}}})`, "items[1]: aux: string expected, got number"},
		{`micro.OpenPicker({items = {}, title = 1})`, "title: string expected, got number"},
		{`micro.OpenPicker({items = {}, hint = true})`, "hint: string expected, got boolean"},
		{`micro.OpenPicker({items = {}, query = "yes"})`, "query: boolean expected, got string"},
		{`micro.OpenPicker({items = {}, onSelect = "f"})`, "onSelect: function expected, got string"},
		{`micro.OpenPicker({items = {}, onClose = {}})`, "onClose: function expected, got table"},
	}
	for _, c := range cases {
		t.Run(c.call, func(t *testing.T) {
			L := newPickerLuaState(t)
			err := L.DoString(c.call)
			var apiError *lua.ApiError
			if !errors.As(err, &apiError) {
				t.Fatalf("error = %v, want a Lua error", err)
			}
			// gopher-lua turns a Go panic into ApiErrorPanic, so this is
			// what tells a raised Lua error from a crash in the parser.
			if apiError.Type != lua.ApiErrorRun {
				t.Errorf("error type = %v, want ApiErrorRun: %v", apiError.Type, err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to contain %q", err, c.want)
			}
			if widget.Active() != nil {
				t.Error("a picker opened despite the bad argument")
			}
		})
	}
}
