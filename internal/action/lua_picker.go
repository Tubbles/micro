package action

import (
	"errors"
	"fmt"

	ulua "github.com/micro-editor/micro/v2/internal/lua"
	"github.com/micro-editor/micro/v2/internal/screen"
	"github.com/micro-editor/micro/v2/internal/widget"
	lua "github.com/yuin/gopher-lua"
)

// luaPickerSpec is the validated content of the options table passed to
// micro.OpenPicker.
type luaPickerSpec struct {
	title    string
	hint     string
	items    []widget.PickerItem
	query    bool
	onSelect *lua.LFunction
	onClose  *lua.LFunction
}

// LuaOpenPicker implements micro.OpenPicker. It is a raw Lua function
// rather than a luar wrapped Go function so that the options table is
// checked field by field and a mistake is reported by its field name.
func LuaOpenPicker(L *lua.LState) int {
	spec, err := luaPickerSpecFromTable(L.CheckTable(1))
	if err != nil {
		L.ArgError(1, err.Error())
	}
	openLuaPicker(spec)
	return 0
}

func luaPickerSpecFromTable(table *lua.LTable) (luaPickerSpec, error) {
	items, itemsErr := luaPickerItems(table.RawGetString("items"))
	title, titleErr := luaField(table, "title", lua.LString(""))
	hint, hintErr := luaField(table, "hint", lua.LString(""))
	query, queryErr := luaField(table, "query", lua.LTrue)
	onSelect, onSelectErr := luaField(table, "onSelect", (*lua.LFunction)(nil))
	onClose, onCloseErr := luaField(table, "onClose", (*lua.LFunction)(nil))
	err := errors.Join(itemsErr, titleErr, hintErr, queryErr, onSelectErr, onCloseErr)
	if err != nil {
		return luaPickerSpec{}, err
	}
	return luaPickerSpec{
		title:    string(title),
		hint:     string(hint),
		items:    items,
		query:    bool(query),
		onSelect: onSelect,
		onClose:  onClose,
	}, nil
}

// luaField reads the optional field name of table, which must hold a
// T when present. fallback also names the expected type in the error:
// Type() does not dereference, so a nil *lua.LFunction works.
func luaField[T lua.LValue](table *lua.LTable, name string, fallback T) (T, error) {
	value := table.RawGetString(name)
	if value == lua.LNil {
		return fallback, nil
	}
	typed, ok := value.(T)
	if !ok {
		return fallback, fmt.Errorf("%s: %s expected, got %s", name, fallback.Type(), value.Type())
	}
	return typed, nil
}

// luaPickerItems rejects holes and non-integer keys instead of skipping
// them, since onSelect reports a position in the plugin's own table.
func luaPickerItems(value lua.LValue) ([]widget.PickerItem, error) {
	if value == lua.LNil {
		return nil, errors.New("items is required")
	}
	table, ok := value.(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("items: array expected, got %s", value.Type())
	}
	if !isLuaArray(table) {
		return nil, errors.New("items: array expected, got a table with holes or non-integer keys")
	}
	items := make([]widget.PickerItem, table.Len())
	for index := range items {
		item, err := luaPickerItem(table.RawGetInt(index + 1))
		if err != nil {
			return nil, fmt.Errorf("items[%d]: %w", index+1, err)
		}
		items[index] = item
	}
	return items, nil
}

// isLuaArray reports whether the keys of table are exactly 1..n.
// ForEach skips nil values, so a hole makes the count fall short of the
// length.
func isLuaArray(table *lua.LTable) bool {
	count := 0
	table.ForEach(func(_, _ lua.LValue) { count++ })
	return count == table.Len()
}

func luaPickerItem(value lua.LValue) (widget.PickerItem, error) {
	switch item := value.(type) {
	case lua.LString:
		return widget.PickerItem{Label: string(item)}, nil
	case *lua.LTable:
		return luaPickerItemFromTable(item)
	}
	return widget.PickerItem{}, fmt.Errorf("string or table expected, got %s", value.Type())
}

func luaPickerItemFromTable(table *lua.LTable) (widget.PickerItem, error) {
	value := table.RawGetString("label")
	label, ok := value.(lua.LString)
	if !ok {
		return widget.PickerItem{}, fmt.Errorf("label: string expected, got %s", value.Type())
	}
	aux, err := luaField(table, "aux", lua.LString(""))
	if err != nil {
		return widget.PickerItem{}, err
	}
	return widget.PickerItem{Label: string(label), Aux: string(aux)}, nil
}

func openLuaPicker(spec luaPickerSpec) {
	onClose := spec.onClose
	widget.Open(widget.NewPicker(widget.PickerOptions{
		Title:    spec.title,
		Hint:     spec.hint,
		Items:    spec.items,
		Query:    spec.query,
		Geometry: widget.Geometry{Kind: widget.GeomScreenRect, Rect: widgetOverlayRect()},
		OnSelect: func(index int) {
			// The close comes first so onSelect may open another picker,
			// and onClose is dropped before it because a selection is not
			// a dismissal.
			onClose = nil
			widget.CloseActive()
			callLuaCallback(spec.onSelect, lua.LNumber(index+1))
		},
		OnClose: func() { callLuaCallback(onClose) },
	}))
}

// callLuaCallback runs a plugin callback in protected mode, as
// Plugin.Call does for plugin hooks, so an error in plugin code is shown
// to the user instead of unwinding through the event loop and exiting
// micro. Picker events are handled on the main loop, which owns ulua.L.
func callLuaCallback(function *lua.LFunction, arguments ...lua.LValue) {
	if function == nil {
		return
	}
	err := ulua.L.CallByParam(lua.P{Fn: function, NRet: 0, Protect: true}, arguments...)
	if err != nil {
		screen.TermMessage(err)
	}
}
