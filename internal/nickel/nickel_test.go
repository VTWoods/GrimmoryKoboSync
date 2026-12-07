package nickel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeBusObject struct {
	dbus.BusObject
	mu       sync.Mutex
	calls    []string
	failOn   string
	failErr  error
	verReply string
}

func (f *fakeBusObject) Call(method string, flags dbus.Flags, args ...any) *dbus.Call {
	f.mu.Lock()
	f.calls = append(f.calls, method)
	failOn := f.failOn
	failErr := f.failErr
	ver := f.verReply
	f.mu.Unlock()

	if failOn != "" && method == failOn {
		return &dbus.Call{Err: failErr}
	}
	if method == DBusInterface+".ndbVersion" {
		return &dbus.Call{Body: []any{ver}}
	}
	return &dbus.Call{}
}

type fakeDBusConn struct {
	obj       *fakeBusObject
	matchErr  error
	closed    bool
	mu        sync.Mutex
	signalChs []chan<- *dbus.Signal
}

func (f *fakeDBusConn) Object(dest string, path dbus.ObjectPath) dbus.BusObject {
	return f.obj
}

func (f *fakeDBusConn) AddMatchSignal(options ...dbus.MatchOption) error {
	return f.matchErr
}

func (f *fakeDBusConn) Signal(ch chan<- *dbus.Signal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signalChs = append(f.signalChs, ch)
}

func (f *fakeDBusConn) RemoveSignal(ch chan<- *dbus.Signal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, existing := range f.signalChs {
		if existing == ch {
			f.signalChs = append(f.signalChs[:i], f.signalChs[i+1:]...)
			return
		}
	}
}

func (f *fakeDBusConn) emit(sig *dbus.Signal) {
	f.mu.Lock()
	chs := append([]chan<- *dbus.Signal(nil), f.signalChs...)
	f.mu.Unlock()
	for _, ch := range chs {
		ch <- sig
	}
}

func (f *fakeDBusConn) Close() error {
	f.closed = true
	return nil
}

func TestDryRunClient(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &DryRunClient{Logger: logger}

	if ver, err := d.Version(); err != nil || ver == "" {
		t.Fatalf("Version() = %q, %v", ver, err)
	}
	if err := d.ForceWifi("enable"); err != nil {
		t.Fatalf("ForceWifi: %v", err)
	}
	if err := d.SetAirplaneMode("disable"); err != nil {
		t.Fatalf("SetAirplaneMode: %v", err)
	}
	if err := d.ConnectWirelessSilently(); err != nil {
		t.Fatalf("ConnectWirelessSilently: %v", err)
	}
	if err := d.OpenProgressDialog("Title", "Body", "Cancel"); err != nil {
		t.Fatalf("OpenProgressDialog: %v", err)
	}
	if err := d.UpdateProgress("Body", 0, 100, 50, "%p%"); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if err := d.CloseProgressDialog(); err != nil {
		t.Fatalf("CloseProgressDialog: %v", err)
	}
	if err := d.Toast(1000, "T", "B"); err != nil {
		t.Fatalf("Toast: %v", err)
	}
	if err := d.ShowAlert("T", "B", "OK"); err != nil {
		t.Fatalf("ShowAlert: %v", err)
	}
	if err := d.RescanBooks(true); err != nil {
		t.Fatalf("RescanBooks: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := d.SubscribeSignals(ctx)
	if err != nil {
		t.Fatalf("SubscribeSignals: %v", err)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected channel to close on cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dry-run signal channel to close")
	}

	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Default logger branch.
	dNil := &DryRunClient{}
	if dNil.log() == nil {
		t.Fatal("expected default logger")
	}
}

func TestDBusClientLifecycleAndMethods(t *testing.T) {
	origConnect := connectSystemBus
	defer func() { connectSystemBus = origConnect }()

	// Connect failure branch.
	connectSystemBus = func() (dbusConn, error) {
		return nil, errors.New("no bus")
	}
	if _, err := NewDBusClient(); err == nil {
		t.Fatal("expected connect error")
	}

	// Version failure branch closes conn.
	failObj := &fakeBusObject{failOn: DBusInterface + ".ndbVersion", failErr: errors.New("not running")}
	failConn := &fakeDBusConn{obj: failObj}
	connectSystemBus = func() (dbusConn, error) { return failConn, nil }
	if _, err := NewDBusClient(); err == nil {
		t.Fatal("expected version check error")
	}
	if !failConn.closed {
		t.Fatal("expected connection to be closed on version error")
	}

	// Happy path.
	obj := &fakeBusObject{verReply: "0.2.0"}
	conn := &fakeDBusConn{obj: obj}
	connectSystemBus = func() (dbusConn, error) { return conn, nil }

	client, err := NewDBusClient()
	if err != nil {
		t.Fatalf("NewDBusClient failed: %v", err)
	}

	if err := client.ForceWifi("enable"); err != nil {
		t.Fatalf("ForceWifi: %v", err)
	}
	if err := client.SetAirplaneMode("disable"); err != nil {
		t.Fatalf("SetAirplaneMode: %v", err)
	}
	if err := client.ConnectWirelessSilently(); err != nil {
		t.Fatalf("ConnectWirelessSilently: %v", err)
	}
	if err := client.OpenProgressDialog("Sync", "Starting", "Cancel"); err != nil {
		t.Fatalf("OpenProgressDialog: %v", err)
	}
	if err := client.UpdateProgress("Halfway", 0, 100, 50, "%p%"); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if err := client.CloseProgressDialog(); err != nil {
		t.Fatalf("CloseProgressDialog: %v", err)
	}
	if err := client.Toast(3000, "Done", "Body"); err != nil {
		t.Fatalf("Toast: %v", err)
	}
	if err := client.ShowAlert("Alert", "Msg", "OK"); err != nil {
		t.Fatalf("ShowAlert: %v", err)
	}
	if err := client.RescanBooks(false); err != nil {
		t.Fatalf("RescanBooks(false): %v", err)
	}
	if err := client.RescanBooks(true); err != nil {
		t.Fatalf("RescanBooks(true): %v", err)
	}

	// Error paths for each method.
	errCases := []struct {
		method string
		fn     func() error
	}{
		{"nsForceWifi", func() error { return client.ForceWifi("enable") }},
		{"wfmSetAirplaneMode", func() error { return client.SetAirplaneMode("enable") }},
		{"wfmConnectWirelessSilently", func() error { return client.ConnectWirelessSilently() }},
		{"dlgConfirmSetTitle", func() error { return client.OpenProgressDialog("T", "B", "C") }},
		{"dlgConfirmSetBody", func() error { return client.UpdateProgress("B", 0, 1, 1, "%p%") }},
		{"dlgConfirmSetProgress", func() error { return client.UpdateProgress("B", 0, 1, 1, "%p%") }},
		{"dlgConfirmClose", func() error { return client.CloseProgressDialog() }},
		{"mwcToast", func() error { return client.Toast(1, "T", "B") }},
		{"dlgConfirmAccept", func() error { return client.ShowAlert("T", "B", "OK") }},
		{"pfmRescanBooks", func() error { return client.RescanBooks(false) }},
	}
	for _, tc := range errCases {
		obj.failOn = DBusInterface + "." + tc.method
		obj.failErr = errors.New("boom")
		if err := tc.fn(); err == nil {
			t.Errorf("expected error when %s fails", tc.method)
		}
	}
	obj.failOn = ""

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !conn.closed {
		t.Fatal("expected Close to close underlying conn")
	}

	// Close on nil conn is a no-op.
	if err := (&DBusClient{}).Close(); err != nil {
		t.Fatalf("Close nil conn: %v", err)
	}
}

func TestDBusClientSubscribeSignalsAndParse(t *testing.T) {
	origConnect := connectSystemBus
	defer func() { connectSystemBus = origConnect }()

	obj := &fakeBusObject{verReply: "0.2.0"}
	conn := &fakeDBusConn{obj: obj}
	connectSystemBus = func() (dbusConn, error) { return conn, nil }

	client, err := NewDBusClient()
	if err != nil {
		t.Fatalf("NewDBusClient: %v", err)
	}

	// AddMatchSignal error path.
	conn.matchErr = errors.New("match denied")
	if _, err := client.SubscribeSignals(context.Background()); err == nil {
		t.Fatal("expected AddMatchSignal error")
	}
	conn.matchErr = nil

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := client.SubscribeSignals(ctx)
	if err != nil {
		t.Fatalf("SubscribeSignals: %v", err)
	}

	conn.emit(nil)
	conn.emit(&dbus.Signal{Name: "other.Signal"})
	conn.emit(&dbus.Signal{Name: DBusInterface + "." + string(SignalNetworkConnected)})
	conn.emit(&dbus.Signal{Name: DBusInterface + "." + string(SignalDoneProcessing)})
	conn.emit(&dbus.Signal{Name: DBusInterface + "." + string(SignalDialogResult), Body: []any{int32(0)}})
	conn.emit(&dbus.Signal{Name: DBusInterface + "." + string(SignalDialogResult), Body: []any{int(1)}})
	conn.emit(&dbus.Signal{Name: DBusInterface + "." + string(SignalDialogResult), Body: []any{uint32(2)}})

	var events []SignalEvent
	for i := 0; i < 5; i++ {
		select {
		case ev := <-ch:
			events = append(events, ev)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for signal %d", i)
		}
	}
	if events[0].Type != SignalNetworkConnected ||
		events[1].Type != SignalDoneProcessing ||
		events[2].Result != 0 ||
		events[3].Result != 1 ||
		events[4].Result != 2 {
		t.Fatalf("unexpected events: %+v", events)
	}

	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected channel closed after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for close")
	}
}
