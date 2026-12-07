package nickel

import (
	"context"
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"
)

type dbusConn interface {
	Object(dest string, path dbus.ObjectPath) dbus.BusObject
	AddMatchSignal(options ...dbus.MatchOption) error
	Signal(ch chan<- *dbus.Signal)
	RemoveSignal(ch chan<- *dbus.Signal)
	Close() error
}

var connectSystemBus = func() (dbusConn, error) {
	return dbus.ConnectSystemBus()
}

// DBusClient communicates directly with NickelDBus over the system D-Bus.
type DBusClient struct {
	conn dbusConn
	obj  dbus.BusObject
	mu   sync.Mutex
}

// NewDBusClient connects to the system D-Bus and verifies that NickelDBus is reachable.
func NewDBusClient() (*DBusClient, error) {
	conn, err := connectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("connect system D-Bus: %w", err)
	}

	c := &DBusClient{
		conn: conn,
		obj:  conn.Object(DBusService, dbus.ObjectPath(DBusPath)),
	}

	if _, err := c.Version(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("NickelDBus not available on system bus (is NickelDBus installed?): %w", err)
	}

	return c, nil
}

// Close closes the underlying D-Bus connection.
func (c *DBusClient) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *DBusClient) call(method string, args ...any) *dbus.Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.obj.Call(DBusInterface+"."+method, 0, args...)
}

// Version returns the installed NickelDBus version string.
func (c *DBusClient) Version() (string, error) {
	var ver string
	if err := c.call("ndbVersion").Store(&ver); err != nil {
		return "", fmt.Errorf("ndbVersion: %w", err)
	}
	return ver, nil
}

// ForceWifi toggles Nickel's ForceWifiOn developer setting ("enable", "disable", or "toggle").
func (c *DBusClient) ForceWifi(action string) error {
	if err := c.call("nsForceWifi", action).Err; err != nil {
		return fmt.Errorf("nsForceWifi(%q): %w", action, err)
	}
	return nil
}

// SetAirplaneMode controls airplane mode ("enable", "disable", or "toggle").
func (c *DBusClient) SetAirplaneMode(action string) error {
	if err := c.call("wfmSetAirplaneMode", action).Err; err != nil {
		return fmt.Errorf("wfmSetAirplaneMode(%q): %w", action, err)
	}
	return nil
}

// ConnectWirelessSilently instructs Nickel to connect to a saved Wi-Fi network without prompting.
func (c *DBusClient) ConnectWirelessSilently() error {
	if err := c.call("wfmConnectWirelessSilently").Err; err != nil {
		return fmt.Errorf("wfmConnectWirelessSilently: %w", err)
	}
	return nil
}

// OpenProgressDialog creates and displays a modal flexible confirmation dialog with a Cancel button.
func (c *DBusClient) OpenProgressDialog(title, body, cancelText string) error {
	steps := []struct {
		method string
		args   []any
	}{
		{"dlgConfirmCreate", []any{false}},
		{"dlgConfirmSetTitle", []any{title}},
		{"dlgConfirmSetBody", []any{body}},
		{"dlgConfirmSetModal", []any{true}},
		{"dlgConfirmSetReject", []any{cancelText}},
		{"dlgConfirmSetProgress", []any{int32(-1), int32(-1), int32(-1), ""}},
		{"dlgConfirmShow", nil},
	}
	for _, s := range steps {
		if err := c.call(s.method, s.args...).Err; err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}
	return nil
}

// UpdateProgress updates the open flexible dialog's body text and progress bar.
// Passing -1 for min, max, or val hides the progress bar.
func (c *DBusClient) UpdateProgress(body string, min, max, val int, format string) error {
	if err := c.call("dlgConfirmSetBody", body).Err; err != nil {
		return fmt.Errorf("dlgConfirmSetBody: %w", err)
	}
	if err := c.call("dlgConfirmSetProgress", int32(min), int32(max), int32(val), format).Err; err != nil {
		return fmt.Errorf("dlgConfirmSetProgress: %w", err)
	}
	return nil
}

// CloseProgressDialog dismisses the currently open flexible confirmation dialog.
func (c *DBusClient) CloseProgressDialog() error {
	if err := c.call("dlgConfirmClose").Err; err != nil {
		return fmt.Errorf("dlgConfirmClose: %w", err)
	}
	return nil
}

// Toast shows a brief native Kobo toast notification.
func (c *DBusClient) Toast(durationMs int, title, body string) error {
	if err := c.call("mwcToast", int32(durationMs), title, body).Err; err != nil {
		return fmt.Errorf("mwcToast: %w", err)
	}
	return nil
}

// ShowAlert displays a single-button confirmation dialog.
func (c *DBusClient) ShowAlert(title, body, acceptText string) error {
	if err := c.call("dlgConfirmAccept", title, body, acceptText).Err; err != nil {
		return fmt.Errorf("dlgConfirmAccept: %w", err)
	}
	return nil
}

// RescanBooks triggers Nickel's content importer (abbreviated or full rescan).
func (c *DBusClient) RescanBooks(full bool) error {
	method := "pfmRescanBooks"
	if full {
		method = "pfmRescanBooksFull"
	}
	if err := c.call(method).Err; err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
}

// SubscribeSignals listens for NickelDBus signals until ctx is cancelled.
func (c *DBusClient) SubscribeSignals(ctx context.Context) (<-chan SignalEvent, error) {
	if err := c.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(dbus.ObjectPath(DBusPath)),
		dbus.WithMatchInterface(DBusInterface),
	); err != nil {
		return nil, fmt.Errorf("add D-Bus signal match: %w", err)
	}

	raw := make(chan *dbus.Signal, 32)
	c.conn.Signal(raw)

	out := make(chan SignalEvent, 32)
	go func() {
		defer close(out)
		defer c.conn.RemoveSignal(raw)
		for {
			select {
			case <-ctx.Done():
				return
			case sig, ok := <-raw:
				if !ok {
					return
				}
				ev, matched := parseSignal(sig)
				if !matched {
					continue
				}
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return out, nil
}

func parseSignal(sig *dbus.Signal) (SignalEvent, bool) {
	if sig == nil {
		return SignalEvent{}, false
	}
	switch sig.Name {
	case DBusInterface + "." + string(SignalNetworkConnected):
		return SignalEvent{Type: SignalNetworkConnected}, true
	case DBusInterface + "." + string(SignalDoneProcessing):
		return SignalEvent{Type: SignalDoneProcessing}, true
	case DBusInterface + "." + string(SignalDialogResult):
		ev := SignalEvent{Type: SignalDialogResult}
		if len(sig.Body) > 0 {
			switch v := sig.Body[0].(type) {
			case int32:
				ev.Result = int(v)
			case int:
				ev.Result = v
			case uint32:
				ev.Result = int(v)
			}
		}
		return ev, true
	default:
		return SignalEvent{}, false
	}
}
