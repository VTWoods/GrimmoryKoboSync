package nickel

import (
	"context"
	"log/slog"
)

const (
	DBusService   = "com.github.shermp.nickeldbus"
	DBusPath      = "/nickeldbus"
	DBusInterface = "com.github.shermp.nickeldbus"
)

// SignalType identifies a NickelDBus signal emitted by Nickel.
type SignalType string

const (
	SignalNetworkConnected SignalType = "wmNetworkConnected"
	SignalDialogResult     SignalType = "dlgConfirmResult"
	SignalDoneProcessing   SignalType = "pfmDoneProcessing"
)

// SignalEvent represents a typed NickelDBus signal received over D-Bus.
type SignalEvent struct {
	Type   SignalType
	Result int
}

// Client abstracts all NickelDBus interactions so callers can be tested without Kobo hardware.
type Client interface {
	Close() error
	Version() (string, error)

	// Wireless management
	ForceWifi(action string) error
	SetAirplaneMode(action string) error
	ConnectWirelessSilently() error

	// Progress & notification UI
	OpenProgressDialog(title, body, cancelText string) error
	UpdateProgress(body string, min, max, val int, format string) error
	CloseProgressDialog() error
	Toast(durationMs int, title, body string) error
	ShowAlert(title, body, acceptText string) error

	// Library refresh
	RescanBooks(full bool) error

	// Signal subscription
	SubscribeSignals(ctx context.Context) (<-chan SignalEvent, error)
}

// DryRunClient implements Client by logging calls instead of talking to D-Bus.
// Useful for testing sync runs on a development workstation.
type DryRunClient struct {
	Logger *slog.Logger
}

func (d *DryRunClient) log() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.Default()
}

func (d *DryRunClient) Close() error { return nil }

func (d *DryRunClient) Version() (string, error) { return "dry-run-0.2.0", nil }

func (d *DryRunClient) ForceWifi(action string) error {
	d.log().Info("nickel[dry-run]: nsForceWifi", "action", action)
	return nil
}

func (d *DryRunClient) SetAirplaneMode(action string) error {
	d.log().Info("nickel[dry-run]: wfmSetAirplaneMode", "action", action)
	return nil
}

func (d *DryRunClient) ConnectWirelessSilently() error {
	d.log().Info("nickel[dry-run]: wfmConnectWirelessSilently")
	return nil
}

func (d *DryRunClient) OpenProgressDialog(title, body, cancelText string) error {
	d.log().Info("nickel[dry-run]: open progress dialog", "title", title, "body", body, "cancel", cancelText)
	return nil
}

func (d *DryRunClient) UpdateProgress(body string, min, max, val int, format string) error {
	d.log().Info("nickel[dry-run]: update progress", "body", body, "min", min, "max", max, "val", val, "format", format)
	return nil
}

func (d *DryRunClient) CloseProgressDialog() error {
	d.log().Info("nickel[dry-run]: dlgConfirmClose")
	return nil
}

func (d *DryRunClient) Toast(durationMs int, title, body string) error {
	d.log().Info("nickel[dry-run]: mwcToast", "duration_ms", durationMs, "title", title, "body", body)
	return nil
}

func (d *DryRunClient) ShowAlert(title, body, acceptText string) error {
	d.log().Info("nickel[dry-run]: dlgConfirmAccept", "title", title, "body", body, "accept", acceptText)
	return nil
}

func (d *DryRunClient) RescanBooks(full bool) error {
	d.log().Info("nickel[dry-run]: rescan books", "full", full)
	return nil
}

func (d *DryRunClient) SubscribeSignals(ctx context.Context) (<-chan SignalEvent, error) {
	ch := make(chan SignalEvent)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}
