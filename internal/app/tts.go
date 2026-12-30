package app

import (
	"peanuts/internal/tool"
)

// syncTTSTool registers or removes the tts_send tool to match the dynamic
// tts.enabled setting.
func (a *App) syncTTSTool() {
	if a == nil || a.tools == nil || a.ttsSvc == nil || a.cfgMgr == nil {
		return
	}
	if a.cfgMgr.Current().Config().TTS.Enabled {
		a.tools.Register(tool.TTSSend{Synth: a.ttsSvc})
		return
	}
	a.tools.Unregister(tool.TTSSend{}.Name())
}
