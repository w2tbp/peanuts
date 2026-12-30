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
// App.bindMu.
type bindSession struct {
	channelID string
	phase     string // waiting | saving | failed
	url       string
	issuedAt  time.Time
	appID     string
	reason    string
	cancel    context.CancelFunc
}

// bindTarget returns the index and config of the QQ channel that QR binding
// operates on: the first enabled qqofficial channel.
func (a *App) bindTarget() (int, config.ChannelConfig, bool) {
	cfg := a.cfgMgr.Current().Config()
	for i, ch := range cfg.Channels {
		if ch.Enabled && ch.Kind == "qqofficial" {
			return i, ch, true
		}
	}
	return -1, config.ChannelConfig{}, false
}

// bindLockedBy reports "file" or "env" when the channel credentials are
// provided by config.yaml or environment variables (and therefore locked).
func (a *App) bindLockedBy(idx int) string {
	snap := a.cfgMgr.Current()
	for _, key := range []string{
		fmt.Sprintf("channels.%d.app_id", idx),
		fmt.Sprintf("channels.%d.app_secret", idx),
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

// BindState implements server.Binder.
func (a *App) BindState() server.BindState {
	idx, cc, ok := a.bindTarget()
	if !ok {
		return server.BindState{
			Phase:  "unavailable",
			Reason: "配置中没有启用的 qqofficial 通道，请在 config.yaml 的 channels 中添加 qqofficial 通道",
		}
	}
	bound := cc.AppID != "" && cc.AppSecret != ""
	st := server.BindState{
		ChannelID: cc.ID,
		Bound:     bound,
		LockedBy:  a.bindLockedBy(idx),
	}
	a.bindMu.Lock()
	sess := a.bindSess
	if sess != nil && sess.channelID == cc.ID {
		st.Phase = sess.phase
		st.URL = sess.url
		if !sess.issuedAt.IsZero() {
			issued := sess.issuedAt
			st.IssuedAt = &issued
		}
		st.Reason = sess.reason
		st.AppID = sess.appID
		a.bindMu.Unlock()
		if st.AppID == "" && bound {
			st.AppID = cc.AppID
		}
		return st
	}
	a.bindMu.Unlock()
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
func (a *App) StartBind(ctx context.Context) (server.BindState, error) {
	idx, cc, ok := a.bindTarget()
	if !ok {
		return a.BindState(), errors.New("配置中没有启用的 qqofficial 通道")
	}
	if by := a.bindLockedBy(idx); by != "" {
		return a.BindState(), bindLockedError(by)
	}
	a.bindMu.Lock()
	sess := a.bindSess
	if sess != nil && sess.channelID == cc.ID && (sess.phase == "waiting" || sess.phase == "saving") {
		a.bindMu.Unlock()
		return a.BindState(), nil
	}
	a.bindMu.Unlock()
	if cc.AppID != "" && cc.AppSecret != "" {
		return a.BindState(), nil
	}
	if err := a.startBindSession(cc.ID); err != nil {
		return a.BindState(), err
	}
	return a.BindState(), nil
}

// RefreshBind implements server.Binder: it discards the current QR task (if
// any) and creates a new one, even when the channel is already bound.
func (a *App) RefreshBind(ctx context.Context) (server.BindState, error) {
	idx, cc, ok := a.bindTarget()
	if !ok {
		return a.BindState(), errors.New("配置中没有启用的 qqofficial 通道")
	}
	if by := a.bindLockedBy(idx); by != "" {
		return a.BindState(), bindLockedError(by)
	}
	if err := a.startBindSession(cc.ID); err != nil {
		return a.BindState(), err
	}
	return a.BindState(), nil
}

// Unbind implements server.Binder: it cancels any bind task, removes stored
// credentials from SQLite and stops the channel runtime.
func (a *App) Unbind(ctx context.Context) (server.BindState, error) {
	idx, cc, ok := a.bindTarget()
	if !ok {
		return a.BindState(), errors.New("配置中没有启用的 qqofficial 通道")
	}
	if by := a.bindLockedBy(idx); by != "" {
		return a.BindState(), bindLockedError(by)
	}
	a.bindMu.Lock()
	if a.bindSess != nil {
		if a.bindSess.cancel != nil {
			a.bindSess.cancel()
		}
		a.bindSess = nil
	}
	a.bindMu.Unlock()

	a.bindOp.Lock()
	defer a.bindOp.Unlock()

	idKey := fmt.Sprintf("channels.%d.app_id", idx)
	secKey := fmt.Sprintf("channels.%d.app_secret", idx)
	if err := a.db.DeleteSetting(ctx, idKey); err != nil {
		return a.BindState(), err
	}
	if err := a.db.DeleteSetting(ctx, secKey); err != nil {
		return a.BindState(), err
	}
	if err := a.cfgMgr.UnsetDynamic(idKey, secKey); err != nil {
		return a.BindState(), err
	}
	a.deactivateChannel(cc.ID)
	a.log.Info("channel unbound", "channel", cc.ID)
	return a.BindState(), nil
}

// startBindSession creates a bind task and launches the poll worker. The
// previous session, if any, is cancelled.
func (a *App) startBindSession(channelID string) error {
	a.bindMu.Lock()
	if a.bindSess != nil && a.bindSess.cancel != nil {
		a.bindSess.cancel()
	}
	sess := &bindSession{channelID: channelID, phase: "waiting"}
	a.bindSess = sess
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
	if a.bindSess != sess {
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
	if a.bindSess != sess {
		return
	}
	sess.phase = "failed"
	sess.reason = reason
	sess.url = ""
}

func (a *App) bindSetSaving(sess *bindSession) {
	a.bindMu.Lock()
	defer a.bindMu.Unlock()
	if a.bindSess != sess {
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
			if a.bindSess != sess {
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
			if a.bindSess == sess {
				a.bindSess = nil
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
	idx := -1
	for i, ch := range cfg.Channels {
		if ch.ID == channelID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("channel %s no longer exists in config", channelID)
	}
	idKey := fmt.Sprintf("channels.%d.app_id", idx)
	secKey := fmt.Sprintf("channels.%d.app_secret", idx)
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
