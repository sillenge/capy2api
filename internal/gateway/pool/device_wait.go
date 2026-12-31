package pool

import (
	"context"
	"errors"
	"time"
)

var (
	ErrDeviceUnbound = errors.New("账号缺少设备 ID 或设备凭据，请先绑定设备")
	ErrTunnelOffline = errors.New("设备隧道尚未就绪，请检查设备连接并稍后重试")
)

// WaitForDevice gives a starting or reconnecting tunnel time to finish the
// handshake. Do not reserve a lease or wait for accounts outside the key scope.
func (p *Pool) WaitForDevice(ctx context.Context, model string, wait time.Duration) error {
	if !p.cfg.DeviceTunnel.Enabled {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		wake := p.wakeCh
		state := p.deviceStateLocked(ctx, model)
		p.mu.Unlock()
		if state != ErrTunnelOffline {
			return state
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrTunnelOffline
		case <-wake:
		}
	}
}

func (p *Pool) deviceStateLocked(ctx context.Context, model string) error {
	var pending error
	now := time.Now()
	for _, e := range p.entries {
		if !e.Acc.Enabled || !e.permits(ctx) {
			continue
		}
		e.mu.Lock()
		eligible := !e.disabled && (!now.Before(e.breakUntil) || e.offlineBroken) && e.supportsModelLocked(model)
		ready := e.usableLocked(now)
		e.mu.Unlock()
		if !eligible {
			continue
		}
		if ready {
			return nil
		}
		if e.Acc.HasTunnelBinding() {
			pending = ErrTunnelOffline
		} else if pending == nil {
			pending = ErrDeviceUnbound
		}
	}
	// Normal selection handles empty groups, cooldowns and unavailable models.
	return pending
}
