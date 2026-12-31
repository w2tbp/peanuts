package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"peanuts/internal/config"
	"peanuts/internal/persona"
	"peanuts/internal/pipeline"
)

// Bot data lives under <data>/bots/<id>/persona so every QQ bot has its own
// direct.md/group.md, lessons, worldbook and sticker-levels.md. Missing bot
// files fall back to the global persona files, which act as defaults.
func (a *App) botRoot(id string) string {
	return filepath.Join(a.opts.DataDir, "bots", id)
}

func (a *App) ensureBotDirs(id string) error {
	if !config.ValidChannelID(id) {
		return fmt.Errorf("invalid channel id %q", id)
	}
	for _, dir := range []string{
		filepath.Join(a.botRoot(id), "persona", "lessons"),
		filepath.Join(a.botRoot(id), "persona", "worldbook"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) personaPathsFor(channelID string) personaPaths {
	if channelID == "" || !config.ValidChannelID(channelID) {
		return a.personaFiles
	}
	root := filepath.Join(a.botRoot(channelID), "persona")
	paths := personaPaths{
		direct:        filepath.Join(root, personaPathDirect),
		group:         filepath.Join(root, personaPathGroup),
		lessons:       filepath.Join(root, "lessons"),
		worldbook:     filepath.Join(root, "worldbook"),
		stickerLevels: filepath.Join(root, personaPathStickerLevels),
	}
	// Global files/directories remain the default when a bot has none.
	if !isRegularFile(paths.direct) {
		paths.direct = a.personaFiles.direct
	}
	if !isRegularFile(paths.group) {
		paths.group = a.personaFiles.group
	}
	if !isRegularFile(paths.stickerLevels) {
		paths.stickerLevels = a.personaFiles.stickerLevels
	}
	if !dirHasMarkdown(paths.lessons) {
		paths.lessons = a.personaFiles.lessons
	}
	if !dirHasMarkdown(paths.worldbook) {
		paths.worldbook = a.personaFiles.worldbook
	}
	return paths
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func dirHasMarkdown(dir string) bool {
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			return true
		}
	}
	return false
}

type cachedBotPersona struct {
	sig    string
	loader *persona.FileLoader
}

// botPersonaRouter caches a FileLoader per channel ID and rebuilds it when the
// set of existing persona files changes (files are hot-reloaded by the loader).
type botPersonaRouter struct {
	mu      sync.RWMutex
	cache   map[string]cachedBotPersona
	app     *App
	enabled bool
	log     *slog.Logger
}

func newBotPersonaRouter(a *App, enabled bool) *botPersonaRouter {
	return &botPersonaRouter{cache: map[string]cachedBotPersona{}, app: a, enabled: enabled, log: a.log}
}

func (r *botPersonaRouter) For(channelID string) persona.Loader {
	paths := r.app.personaPathsFor(channelID)
	sig := strings.Join([]string{paths.direct, paths.group, paths.lessons, paths.worldbook, paths.stickerLevels}, "\x1f")
	r.mu.RLock()
	if c, ok := r.cache[channelID]; ok && c.sig == sig {
		r.mu.RUnlock()
		return c.loader
	}
	r.mu.RUnlock()
	loader := persona.NewFileLoaderOptions(persona.FileLoaderOptions{
		DirectFile:        paths.direct,
		GroupFile:         paths.group,
		LessonsDir:        paths.lessons,
		WorldbookDir:      paths.worldbook,
		StickerLevelsFile: paths.stickerLevels,
		Enabled:           r.enabled,
		Log:               r.log,
	})
	r.mu.Lock()
	r.cache[channelID] = cachedBotPersona{sig: sig, loader: loader}
	r.mu.Unlock()
	return loader
}

func (r *botPersonaRouter) ClearCache() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.cache {
		c.loader.ClearCache()
	}
}

// wakeWordsFor resolves the compiled wake tables for one bot.
func (a *App) wakeWordsFor(channelID string) pipeline.WakeWordTables {
	wc := a.channelRules(channelID).Wake
	if !wc.Enabled {
		return pipeline.WakeWordTables{}
	}
	return pipeline.WakeWordTables{Strong: wc.Strong, Weak: wc.Weak, Excludes: wc.Excludes}
}

// channelRules returns the effective rules for one bot: global rules are the
// defaults, and any explicitly set channels.<id>.rules.* key overrides its
// matching field. Source (db/file/env) is used as the presence marker so an
// explicit false, 0 or empty string still counts as an override.
func (a *App) channelRules(channelID string) config.RulesConfig {
	snap := a.cfgMgr.Current()
	cfg := snap.Config()
	out := cfg.Rules
	var ov *config.RulesConfig
	for _, cc := range cfg.Channels {
		if cc.ID == channelID {
			ov = cc.Rules
			break
		}
	}
	if ov == nil {
		return out
	}
	has := func(field string) bool {
		return snap.Source("channels."+channelID+".rules."+field) != "default"
	}
	if has("wake.enabled") {
		out.Wake.Enabled = ov.Wake.Enabled
	}
	if has("wake.strong") {
		out.Wake.Strong = ov.Wake.Strong
	}
	if has("wake.weak") {
		out.Wake.Weak = ov.Wake.Weak
	}
	if has("wake.excludes") {
		out.Wake.Excludes = ov.Wake.Excludes
	}
	if has("quiet_window.idle_ms") {
		out.QuietWindow.IdleMS = ov.QuietWindow.IdleMS
	}
	if has("quiet_window.empty_shell_ms") {
		out.QuietWindow.EmptyShellMS = ov.QuietWindow.EmptyShellMS
	}
	if has("quiet_window.max_wait_ms") {
		out.QuietWindow.MaxWaitMS = ov.QuietWindow.MaxWaitMS
	}
	if has("quiet_window.max_fragments") {
		out.QuietWindow.MaxFragments = ov.QuietWindow.MaxFragments
	}
	if has("sticker_level") {
		out.StickerLevel = ov.StickerLevel
	}
	return out
}
