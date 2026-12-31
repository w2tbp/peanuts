package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"peanuts/internal/channel/qqofficial"
	"peanuts/internal/config"
	"peanuts/internal/server"
)

// bindSession is the transient state of one QR binding attempt. Immutable
// fields (channelID) may be read without bindMu; mutable fields are guarded by
// App.bindMu. Each channel has its own session so multiple bots can be bound
// concurrently without cancelling each other's QR tasks.
type bindSession struct {
	channelID string
	phase     string // waiting | saving | failed
	url       string
	issuedAt  time.Time
	appID     string
	reason    string
	cancel    context.CancelFunc
}

// bindTarget resolves the QQ channel that QR binding operates on. An empty
// channelID selects the first enabled qqofficial channel (legacy API routes).
func (a *App) bindTarget(channelID string) (config.ChannelConfig, bool) {
	cfg := a.cfgMgr.Current().Config()
	for _, ch := range cfg.Channels {
		if ch.Kind != "qqofficial" {
			continue
		}
		if channelID == "" && ch.Enabled {
			return ch, true
		}
		if channelID != "" && ch.ID == channelID {
			return ch, true
		}
	}
	return config.ChannelConfig{}, false
}

// bindLockedBy reports "file" or "env" when the channel credentials are
// provided by config.yaml or environment variables (and therefore locked).
func (a *App) bindLockedBy(channelID string) string {
	snap := a.cfgMgr.Current()
	for _, key := range []string{
		"channels." + channelID + ".app_id",
		"channels." + channelID + ".app_secret",
	} {
		if by := snap.Source(key); by == "file" || by == "env" {
			return by
		}
	}
	return ""
}

func bindLockedError(by string) error {
	src := "config.yaml"
	if by == "env" {
		src = "环境变量"
	}
	return fmt.Errorf("机器人凭据由 %s 锁定，无法在管理台修改", src)
}

func bindUnavailable(reason string) server.BindState {
	return server.BindState{Phase: "unavailable", Reason: reason}
}

// BindState implements server.Binder.
func (a *App) BindState(channelID string) server.BindState {
	cc, ok := a.bindTarget(channelID)
	if !ok {
		return bindUnavailable("配置中没有该 qqofficial 通道，请先新增机器人")
	}
	if !cc.Enabled {
		return bindUnavailable("通道已禁用，请先启用再绑定")
	}
	bound := cc.AppID != "" && cc.AppSecret != ""
	st := server.BindState{
		ChannelID: cc.ID,
		Bound:     bound,
		LockedBy:  a.bindLockedBy(cc.ID),
	}
	a.bindMu.Lock()
	sess := a.bindSess[cc.ID]
	if sess != nil {
		st.Phase = sess.phase
		st.URL = sess.url
		if !sess.issuedAt.IsZero() {
			issued := sess.issuedAt
			st.IssuedAt = &issued
		}
		st.Reason = sess.reason
		st.AppID = sess.appID
	}
	a.bindMu.Unlock()
	if sess != nil {
		if st.AppID == "" && bound {
			st.AppID = cc.AppID
		}
		return st
	}
	switch {
	case bound:
		st.Phase = "bound"
		st.AppID = cc.AppID
	case st.LockedBy != "":
		st.Phase = "failed"
		st.Reason = "通道凭据由配置文件/环境变量提供且不完整，无法扫码绑定"
	default:
		st.Phase = "idle"
	}
	return st
}

// StartBind implements server.Binder: it starts a QR bind task for an unbound
// channel. It is idempotent while a QR is waiting; a bound channel returns
// the bound state unchanged (use RefreshBind to rebind).
func (a *App) StartBind(ctx context.Context, channelID string) (server.BindState, error) {
	cc, ok := a.bindTarget(channelID)
	if !ok || !cc.Enabled {
		return a.BindState(channelID), errors.New("通道不存在或已禁用，无法扫码绑定")
	}
	if by := a.bindLockedBy(cc.ID); by != "" {
		return a.BindState(cc.ID), bindLockedError(by)
	}
	a.bindMu.Lock()
	sess := a.bindSess[cc.ID]
	if sess != nil && (sess.phase == "waiting" || sess.phase == "saving") {
		a.bindMu.Unlock()
		return a.BindState(cc.ID), nil
	}
	a.bindMu.Unlock()
	if cc.AppID != "" && cc.AppSecret != "" {
		return a.BindState(cc.ID), nil
	}
	if err := a.startBindSession(cc.ID); err != nil {
		return a.BindState(cc.ID), err
	}
	return a.BindState(cc.ID), nil
}

// RefreshBind implements server.Binder: it discards the current QR task (if
// any) and creates a new one, even when the channel is already bound.
func (a *App) RefreshBind(ctx context.Context, channelID string) (server.BindState, error) {
	cc, ok := a.bindTarget(channelID)
	if !ok || !cc.Enabled {
		return a.BindState(channelID), errors.New("通道不存在或已禁用，无法刷新二维码")
	}
	if by := a.bindLockedBy(cc.ID); by != "" {
		return a.BindState(cc.ID), bindLockedError(by)
	}
	if err := a.startBindSession(cc.ID); err != nil {
		return a.BindState(cc.ID), err
	}
	return a.BindState(cc.ID), nil
}

// Unbind implements server.Binder: it cancels any bind task, removes stored
// credentials from SQLite and stops the channel runtime.
func (a *App) Unbind(ctx context.Context, channelID string) (server.BindState, error) {
	cc, ok := a.bindTarget(channelID)
	if !ok {
		return a.BindState(channelID), errors.New("通道不存在，无法解绑")
	}
	if by := a.bindLockedBy(cc.ID); by != "" {
		return a.BindState(cc.ID), bindLockedError(by)
	}
	a.bindMu.Lock()
	if sess := a.bindSess[cc.ID]; sess != nil {
		if sess.cancel != nil {
			sess.cancel()
		}
		delete(a.bindSess, cc.ID)
	}
	a.bindMu.Unlock()

	a.bindOp.Lock()
	defer a.bindOp.Unlock()

	idKey := "channels." + cc.ID + ".app_id"
	secKey := "channels." + cc.ID + ".app_secret"
	if err := a.db.DeleteSetting(ctx, idKey); err != nil {
		return a.BindState(cc.ID), err
	}
	if err := a.db.DeleteSetting(ctx, secKey); err != nil {
		return a.BindState(cc.ID), err
	}
	if err := a.cfgMgr.UnsetDynamic(idKey, secKey); err != nil {
		return a.BindState(cc.ID), err
	}
	a.deactivateChannel(cc.ID)
	a.log.Info("channel unbound", "channel", cc.ID)
	return a.BindState(cc.ID), nil
}

// startBindSession creates a bind task and launches the poll worker. Only the
// previous session of the same channel is cancelled.
func (a *App) startBindSession(channelID string) error {
	a.bindMu.Lock()
	if a.bindSess == nil {
		a.bindSess = map[string]*bindSession{}
	}
	if prev := a.bindSess[channelID]; prev != nil && prev.cancel != nil {
		prev.cancel()
	}
	sess := &bindSession{channelID: channelID, phase: "waiting"}
	a.bindSess[channelID] = sess
	a.bindMu.Unlock()

	cctx, cancel := context.WithTimeout(a.baseCtx, 10*time.Second)
	task, err := a.bindClient.CreateTask(cctx)
	cancel()
	if err != nil {
		a.bindSetFailed(sess, "创建扫码绑定任务失败: "+err.Error())
		return err
	}

	wctx, wcancel := context.WithCancel(a.baseCtx)
	a.bindMu.Lock()
	if a.bindSess[channelID] != sess {
		a.bindMu.Unlock()
		wcancel()
		return errors.New("bind session superseded")
	}
	sess.url = task.URL
	sess.issuedAt = time.Now()
	sess.phase = "waiting"
	sess.reason = ""
	sess.cancel = wcancel
	a.bindMu.Unlock()

	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.bindWorker(wctx, sess, task)
	}()
	a.log.Info("qq bind task created", "channel", channelID)
	return nil
}

func (a *App) bindSetFailed(sess *bindSession, reason string) {
	a.bindMu.Lock()
	defer a.bindMu.Unlock()
	if a.bindSess[sess.channelID] != sess {
		return
	}
	sess.phase = "failed"
	sess.reason = reason
	sess.url = ""
}

func (a *App) bindSetSaving(sess *bindSession) {
	a.bindMu.Lock()
	defer a.bindMu.Unlock()
	if a.bindSess[sess.channelID] != sess {
		return
	}
	sess.phase = "saving"
}

// bindWorker polls the bind task until completion, expiration (auto refresh)
// or cancellation.
func (a *App) bindWorker(ctx context.Context, sess *bindSession, task qqofficial.BindTask) {
	ticker := time.NewTicker(a.bindClient.PollIntervalOrDefault())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := a.bindClient.Poll(pctx, task)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.log.Warn("qq bind poll failed", "channel", sess.channelID, "err", err)
			continue
		}
		switch res.Status {
		case qqofficial.BindNone, qqofficial.BindPending:
			continue
		case qqofficial.BindExpired:
			a.log.Info("qq bind task expired, refreshing QR", "channel", sess.channelID)
			nctx, ncancel := context.WithTimeout(ctx, 10*time.Second)
			next, err := a.bindClient.CreateTask(nctx)
			ncancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				a.bindSetFailed(sess, "二维码已过期且刷新失败: "+err.Error())
				return
			}
			a.bindMu.Lock()
			if a.bindSess[sess.channelID] != sess {
				a.bindMu.Unlock()
				return
			}
			sess.url = next.URL
			sess.issuedAt = time.Now()
			sess.phase = "waiting"
			sess.reason = ""
			a.bindMu.Unlock()
			task = next
			continue
		case qqofficial.BindCompleted:
			a.bindSetSaving(sess)
			if err := a.saveBinding(ctx, sess.channelID, res.AppID, res.AppSecret); err != nil {
				if ctx.Err() != nil {
					return
				}
				a.log.Error("qq bind save failed", "channel", sess.channelID, "err", err)
				a.bindSetFailed(sess, "保存机器人凭据失败: "+err.Error())
				return
			}
			a.log.Info("qq bot bound via QR", "channel", sess.channelID, "app_id", res.AppID)
			a.bindMu.Lock()
			if a.bindSess[sess.channelID] == sess {
				delete(a.bindSess, sess.channelID)
			}
			a.bindMu.Unlock()
			return
		}
	}
}

// saveBinding persists credentials to SQLite, publishes the new config
// snapshot and starts (or restarts) the channel runtime.
func (a *App) saveBinding(ctx context.Context, channelID, appID, appSecret string) error {
	a.bindOp.Lock()
	defer a.bindOp.Unlock()

	cfg := a.cfgMgr.Current().Config()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("channel %s no longer exists in config", channelID)
	}
	idKey := "channels." + channelID + ".app_id"
	secKey := "channels." + channelID + ".app_secret"
	if err := a.cfgMgr.CanSet(idKey); err != nil {
		return err
	}
	if err := a.cfgMgr.CanSet(secKey); err != nil {
		return err
	}
	idJSON, err := json.Marshal(appID)
	if err != nil {
		return err
	}
	secJSON, err := json.Marshal(appSecret)
	if err != nil {
		return err
	}
	if err := a.db.PutSetting(ctx, idKey, idJSON); err != nil {
		return err
	}
	if err := a.db.PutSetting(ctx, secKey, secJSON); err != nil {
		return err
	}
	if err := a.cfgMgr.SetDynamicMany(map[string]json.RawMessage{
		idKey:  idJSON,
		secKey: secJSON,
	}); err != nil {
		return err
	}
	for _, ch := range a.cfgMgr.Current().Config().Channels {
		if ch.ID == channelID {
			if err := a.activateChannel(ch); err != nil {
				return fmt.Errorf("通道启动失败: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("channel %s missing after bind", channelID)
}
