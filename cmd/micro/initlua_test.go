package main

import (
	"testing"

	"github.com/Tubbles/tcell/v3"
	"github.com/stretchr/testify/assert"
	lua "github.com/yuin/gopher-lua"

	ulua "github.com/micro-editor/micro/v2/internal/lua"
	"github.com/micro-editor/micro/v2/internal/widget"
)

// TestOpenPickerFromPlugin covers the registration in the micro package
// and the key dispatch of the main event loop; the option handling is
// tested in internal/action.
func TestOpenPickerFromPlugin(t *testing.T) {
	t.Cleanup(func() {
		widget.CloseActive()
		ulua.L.SetGlobal("pickedRow", lua.LNil)
	})
	err := ulua.L.DoString(`
		local micro = import("micro")
		micro.OpenPicker({
			items = {"a", "b"},
			onSelect = function(index) pickedRow = index end,
		})`)
	if err != nil {
		t.Fatal(err)
	}

	injectKey(tcell.KeyDown, 0, tcell.ModNone)
	injectKey(tcell.KeyEnter, rune(tcell.KeyEnter), tcell.ModNone)

	assert.Equal(t, lua.LNumber(2), ulua.L.GetGlobal("pickedRow"))
	assert.Nil(t, widget.Active())
}
