package node

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"time"
)

func Log(message string, fields map[string]any) {
	value := map[string]any{
		"time":    time.Now().UTC().Format(time.RFC3339Nano),
		"message": message,
	}
	for key, field := range fields {
		value[key] = field
	}
	encoded, _ := json.Marshal(value)
	fmt.Println(string(encoded))
}

func Run(ctx context.Context) error {
	configuration, err := loadConfig()
	if err != nil {
		return err
	}
	return runConfigured(ctx, configuration, nil)
}

// RunNodeWorker starts only the Node role. Supervisor uses this explicit role
// so the same executable can also host Server and maintenance commands.
func RunNodeWorker(ctx context.Context, args []string) error {
	configuration, err := loadConfigArgs(args)
	if err != nil {
		return err
	}
	return runConfigured(ctx, configuration, nil)
}

func runConfigured(ctx context.Context, configuration config, status *desktopStatus) error {
	if configuration.ExitWithParent {
		if err := enableParentExitGuard(); err != nil {
			return err
		}
	}
	capabilities, err := newCapabilityRuntime(configuration)
	if err != nil {
		return err
	}
	defer capabilities.close()
	stopRootdControl := startRootdControl(ctx, capabilities, configuration.RootdControlSocket)
	defer stopRootdControl()

	client := newControlClient(configuration, capabilities)
	client.desktop = status
	if status != nil {
		status.attach(client)
	}
	defer client.close()
	if runtime.GOOS != "android" {
		stopBroker, err := client.egress.ServeLocal(ctx)
		if err != nil {
			return fmt.Errorf("start local account proxy broker: %w", err)
		}
		defer stopBroker()
	}
	stopResidency := client.startCodexResidency(ctx)
	defer stopResidency()
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		if err := client.register(ctx); err != nil {
			client.updateDesktopRegistration()
			fields := map[string]any{"error": err.Error()}
			// Android needs the exact local request even when resuming an existing
			// enrollment. Never derive an approval target from the display name.
			if runtime.GOOS == "android" && client.state != nil && client.state.Enrollment.Status == "pending" {
				fields["enrollmentId"] = client.state.Enrollment.ID
				fields["verificationCode"] = client.state.Enrollment.VerificationCode
			}
			Log("Mira Node registration failed", fields)
			if !sleepContext(ctx, backoff) {
				break
			}
			if client.nodeID != "" {
				backoff = min(30*time.Second, backoff*2)
			} else {
				// Keep first enrollment responsive while awaiting approval.
				backoff = 3 * time.Second
			}
			continue
		}
		if capabilities.shell != nil {
			capabilities.shell.Start(ctx)
		}
		if capabilities.rootd != nil {
			capabilities.rootd.Start(ctx)
		}
		var sampler heartbeatTelemetry
		if err := client.heartbeat(ctx, &sampler); err != nil {
			Log("initial heartbeat failed", map[string]any{"error": err.Error()})
		}
		if err := client.reconcile(ctx); err != nil {
			Log("initial App Server reconciliation failed", map[string]any{"error": err.Error()})
		}
		syncCtx, stopSync := context.WithCancel(ctx)
		syncDone := make(chan struct{})
		go func() {
			defer close(syncDone)
			if runtime.GOOS == "android" {
				return
			}
			client.syncAccountConnections(syncCtx)
		}()
		start := time.Now()
		err := client.serve(ctx, sampler)
		if time.Since(start) >= time.Minute {
			backoff = 2 * time.Second
		}
		stopSync()
		<-syncDone
		if err != nil && ctx.Err() == nil {
			Log("reverse channel disconnected", map[string]any{"error": err.Error()})
		}
		if !sleepContext(ctx, backoff) {
			break
		}
		backoff = min(30*time.Second, backoff*2)
	}
	return ctx.Err()
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
