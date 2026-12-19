package com.ssine.codexnode;

import android.Manifest;
import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.Typeface;
import android.media.projection.MediaProjectionManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.text.InputType;
import android.view.View;
import android.widget.AdapterView;
import android.widget.ArrayAdapter;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Spinner;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;

@SuppressLint("SetTextI18n")
public final class MainActivity extends Activity {
    private static final int REQUEST_CAPTURE = 1001;
    private EditText serverInput;
    private EditText nodeInput;
    private Spinner modeInput;
    private CheckBox autoStartInput;
    private TextView statusView;
    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable statusUpdater = new Runnable() {
        @Override public void run() {
            updateStatus();
            handler.postDelayed(this, 1000);
        }
    };

    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        setContentView(buildContent());
        populate();
        requestNotificationPermission();
    }

    @Override protected void onResume() {
        super.onResume();
        NodeConfig config = NodeConfig.load(this);
        // Some OEMs suppress package-replaced/boot broadcasts. Opening the app
        // can safely resume an opted-in node, but never undo an explicit Stop.
        if (config.autoStart && config.validate() == null
                && !NodeConfig.isUserStopped(this) && !MiraNodeService.isRunning()) {
            MiraNodeService.start(this);
        }
        handler.post(statusUpdater);
    }

    @Override protected void onPause() {
        handler.removeCallbacks(statusUpdater);
        super.onPause();
    }

    private View buildContent() {
        ScrollView scroll = new ScrollView(this);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        int padding = dp(20);
        content.setPadding(padding, padding, padding, padding);
        scroll.addView(content);
        // Android 15 enforces edge-to-edge; keep controls clear of system bars.
        scroll.setOnApplyWindowInsetsListener((view, insets) -> {
            view.setPadding(insets.getSystemWindowInsetLeft(), insets.getSystemWindowInsetTop(),
                    insets.getSystemWindowInsetRight(), insets.getSystemWindowInsetBottom());
            return insets;
        });

        TextView title = new TextView(this);
        title.setText("Mira Node");
        title.setTextSize(28);
        title.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        content.addView(title);

        TextView version = new TextView(this);
        version.setText("Version " + installedVersion());
        content.addView(version);

        TextView explanation = new TextView(this);
        explanation.setText("Enter your Mira Server URL, then Save and start. Approve this device on the Server website after checking its verification code. Service mode uses the phone's maintenance interface to start a local privileged worker. Mira keeps its app identity; the maintenance session ends on reboot.");
        explanation.setPadding(0, dp(8), 0, dp(16));
        content.addView(explanation);

        serverInput = input(content, "Control Server URL", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        nodeInput = input(content, "Stable node key", InputType.TYPE_CLASS_TEXT);

        label(content, "Privilege mode");
        modeInput = new Spinner(this);
        String[] modes = new String[] {
                "Auto (root, then app)", "Root only", "App only",
                "Service interface (ADB Shell · UID 2000)",
                "Maintenance service (rootd · UID 0)"
        };
        modeInput.setAdapter(new ArrayAdapter<>(this, android.R.layout.simple_spinner_dropdown_item, modes));
        content.addView(modeInput);

        autoStartInput = new CheckBox(this);
        autoStartInput.setText("Start after reboot or app upgrade");
        content.addView(autoStartInput);

        statusView = new TextView(this);
        statusView.setPadding(0, dp(12), 0, dp(12));
        statusView.setTextIsSelectable(true);
        content.addView(statusView);

        button(content, "Save and start", view -> saveAndStart());
        button(content, "Stop", view -> MiraNodeService.stop(this));
        LinearLayout shellControls = new LinearLayout(this);
        shellControls.setOrientation(LinearLayout.VERTICAL);
        content.addView(shellControls);
        label(shellControls, "Android 11+ · Open the system maintenance interface, then pair this phone in split screen with Developer options → Wireless debugging. The interface runs at UID 2000. Turning off debugging leaves it running; Stop Mira ends it. SSH stays in app mode.");
        button(shellControls, "Open developer options", view -> {
            try { startActivity(new Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS)); }
            catch (RuntimeException error) {
                Toast.makeText(this, "Enable Developer options in Android settings", Toast.LENGTH_LONG).show();
            }
        });
        button(shellControls, "Pair this phone", view -> configureShell(true));
        button(shellControls, "Enter connection port", view -> configureShell(false));
        LinearLayout maintenanceControls = new LinearLayout(this);
        maintenanceControls.setOrientation(LinearLayout.VERTICAL);
        content.addView(maintenanceControls);
        TextView maintenanceStatus = new TextView(this);
        maintenanceStatus.setTextIsSelectable(true);
        maintenanceStatus.setText("Maintenance service not started.");
        maintenanceStatus.setPadding(0, dp(10), 0, 0);
        maintenanceControls.addView(maintenanceStatus);
        TextView maintenanceDiagnostics = new TextView(this);
        maintenanceDiagnostics.setTypeface(Typeface.MONOSPACE);
        maintenanceDiagnostics.setTextSize(11);
        maintenanceDiagnostics.setTextIsSelectable(true);
        maintenanceDiagnostics.setVisibility(View.GONE);
        maintenanceControls.addView(maintenanceDiagnostics);
        Button maintenanceButton = button(maintenanceControls, "Start maintenance service", null);
        maintenanceButton.setOnClickListener(view -> startRootd(
                maintenanceStatus, maintenanceDiagnostics, maintenanceButton));
        button(maintenanceControls, "Show diagnostics", view -> {
            boolean show = maintenanceDiagnostics.getVisibility() != View.VISIBLE;
            maintenanceDiagnostics.setVisibility(show ? View.VISIBLE : View.GONE);
            ((Button) view).setText(show ? "Hide diagnostics" : "Show diagnostics");
        });
        maintenanceControls.setVisibility(View.GONE);
        shellControls.setVisibility(View.GONE);
        modeInput.setOnItemSelectedListener(new AdapterView.OnItemSelectedListener() {
            @Override public void onItemSelected(AdapterView<?> parent, View view, int position, long id) {
                shellControls.setVisibility(position == 3 || position == 4 ? View.VISIBLE : View.GONE);
                maintenanceControls.setVisibility(position == 4 ? View.VISIBLE : View.GONE);
            }
            @Override public void onNothingSelected(AdapterView<?> parent) {}
        });
        button(content, "Reset identity and enroll again", view -> resetIdentity());
        button(content, "Request / verify root", view -> MiraNodeService.requestRootProbe(this));
        button(content, "Enable non-root UI control", view ->
                startActivity(new Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS)));
        button(content, "Grant screen sharing (fallback capture)", view -> requestScreenCapture());
        button(content, "Grant shared-file access", view -> requestAllFilesAccess());
        button(content, "Check for updates", view -> checkForUpdates((Button) view));
        TextView backgroundHelp = new TextView(this);
        backgroundHelp.setText("If Android blocks restart after an upgrade or reboot, allow Auto-launch / background activity in system app settings. Opening Mira also resumes an opted-in node; Stop keeps it stopped.");
        content.addView(backgroundHelp);
        button(content, "Android app settings", view -> startActivity(new Intent(
                Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:" + getPackageName()))));
        return scroll;
    }

    private String installedVersion() {
        try { return getPackageManager().getPackageInfo(getPackageName(), 0).versionName; }
        catch (PackageManager.NameNotFoundException impossible) { return "unknown"; }
    }

    private void checkForUpdates(Button button) {
        button.setEnabled(false);
        button.setText("Checking GitHub Releases…");
        new Thread(() -> {
            try {
                ReleaseUpdate release = ReleaseUpdate.latest(installedVersion());
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    button.setEnabled(true);
                    button.setText("Check for updates");
                    if (!release.newer) {
                        Toast.makeText(this, "Mira " + installedVersion() + " is up to date", Toast.LENGTH_LONG).show();
                        return;
                    }
                    new AlertDialog.Builder(this)
                            .setTitle("Mira " + release.version + " is available")
                            .setMessage("Download the signed APK in your browser and open it to confirm the update. Updates from an official Mira release preserve this device's identity and settings. Android may ask you to allow installation from your browser. Running sessions may disconnect during installation.")
                            .setNegativeButton("Later", null)
                            .setPositiveButton("Download APK", (dialog, which) -> {
                                try { startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(release.downloadUrl))); }
                                catch (RuntimeException error) { Toast.makeText(this, "No browser available", Toast.LENGTH_LONG).show(); }
                            }).show();
                });
            } catch (Exception error) {
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    button.setEnabled(true);
                    button.setText("Check for updates");
                    Toast.makeText(this, "Could not check GitHub Releases. Check your network and try again.", Toast.LENGTH_LONG).show();
                });
            }
        }, "mira-release-check").start();
    }

    private void resetIdentity() {
        MiraNodeService.stop(this);
        boolean removed = NodeConfig.resetIdentity(this);
        NodeConfig value = NodeConfig.load(this);
        NodeConfig.save(this, value.serverUrl, value.nodeKey, value.requestedMode, value.autoStart);
        Toast.makeText(this, removed ? "Node identity removed" : "No saved Node identity", Toast.LENGTH_LONG).show();
        updateStatus();
    }

    private void populate() {
        NodeConfig value = NodeConfig.load(this);
        serverInput.setText(value.serverUrl);
        nodeInput.setText(value.nodeKey);
        modeInput.setSelection(value.requestedMode.equals("root") ? 1
                : value.requestedMode.equals("app") ? 2
                : value.requestedMode.equals("shell") ? 3
                : value.requestedMode.equals("rootd") ? 4 : 0);
        autoStartInput.setChecked(value.autoStart);
        updateStatus();
    }

    private void saveAndStart() {
        String mode = modeInput.getSelectedItemPosition() == 1 ? "root"
                : modeInput.getSelectedItemPosition() == 2 ? "app"
                : modeInput.getSelectedItemPosition() == 3 ? "shell"
                : modeInput.getSelectedItemPosition() == 4 ? "rootd" : "auto";
        if (("shell".equals(mode) || "rootd".equals(mode)) && Build.VERSION.SDK_INT < 30) {
            Toast.makeText(this, "Wireless debugging requires Android 11 or later", Toast.LENGTH_LONG).show();
            return;
        }
        NodeConfig before = NodeConfig.load(this);
        NodeConfig value = NodeConfig.save(this, serverInput.getText().toString(),
                nodeInput.getText().toString(), mode,
                autoStartInput.isChecked());
        String error = value.validate();
        if (error != null) {
            Toast.makeText(this, error, Toast.LENGTH_LONG).show();
            return;
        }
        WirelessShell activeShell = MiraNodeService.shell();
        if ((mode.equals("shell") || mode.equals("rootd")) && mode.equals(before.requestedMode)
                && value.nodeKey.equals(before.nodeKey) && value.serverUrl.equals(before.serverUrl)
                && activeShell != null && activeShell.ready()) {
            // Re-saving unchanged settings must not tear down a detached worker.
            return;
        }
        MiraNodeService.start(this);
    }

    private void configureShell(boolean pair) {
        WirelessShell shell = MiraNodeService.shell();
        if (shell == null || shell.ready()) {
            Toast.makeText(this, shell == null ? "Select the service interface and Save and start first"
                    : "The service interface is already ready", Toast.LENGTH_LONG).show();
            return;
        }
        LinearLayout fields = new LinearLayout(this);
        fields.setOrientation(LinearLayout.VERTICAL);
        fields.setPadding(dp(22), dp(8), dp(22), 0);
        EditText port = input(fields, pair ? "Port in the pairing code dialog"
                : "Port beside IP address on the Wireless debugging page", InputType.TYPE_CLASS_NUMBER);
        EditText pin = pair ? input(fields, "Six-digit Wi-Fi pairing code",
                InputType.TYPE_CLASS_NUMBER | InputType.TYPE_NUMBER_VARIATION_PASSWORD) : null;
        if (pin != null) {
            pin.setSaveEnabled(false);
            pin.setImportantForAutofill(View.IMPORTANT_FOR_AUTOFILL_NO);
        }
        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(pair ? "Pair with this phone" : "Connect to this phone")
                .setView(fields).setNegativeButton("Cancel", null)
                .setPositiveButton(pair ? "Pair" : "Connect", null).create();
        dialog.setOnShowListener(ignored -> dialog.getButton(AlertDialog.BUTTON_POSITIVE)
                .setOnClickListener(view -> {
                    int number;
                    try { number = Integer.parseInt(port.getText().toString()); }
                    catch (NumberFormatException error) { number = 0; }
                    if (number < 1024 || number > 65535) {
                        port.setError("Use a port between 1024 and 65535");
                        return;
                    }
                    String code = pin == null ? null : pin.getText().toString();
                    if (pin != null && !code.matches("[0-9]{6}")) {
                        pin.setError("Enter all six digits");
                        return;
                    }
                    if (!shell.submit(pair ? 0 : number, pair ? number : 0, code)) {
                        Toast.makeText(this, "Check the current service interface status", Toast.LENGTH_SHORT).show();
                    }
                    dialog.dismiss();
                }));
        dialog.setOnDismissListener(ignored -> { if (pin != null) pin.setText(""); });
        dialog.show();
    }

    private void startRootd(TextView status, TextView diagnostics, Button button) {
        button.setEnabled(false);
        status.setText("Preparing maintenance components…");
        diagnostics.setText("");
        new Thread(() -> {
            StringBuilder log = new StringBuilder();
            try {
                File assets = RootdAssets.install(this);
                runOnUiThread(() -> status.setText("Opening service interface…"));
                RootdControlClient.request(this, new JSONObject()
                        .put("action", "install")
                        .put("source", assets.getAbsolutePath()));
                runOnUiThread(() -> status.setText("Establishing maintenance session…"));
                JSONObject started = RootdControlClient.request(this,
                        new JSONObject().put("action", "start"));
                String processId = started.optString("processId", "");
                if (processId.isEmpty()) throw new Exception("maintenance process id missing");
                long cursor = 0;
                while (true) {
                    JSONObject view = RootdControlClient.request(this, new JSONObject()
                            .put("action", "poll")
                            .put("processId", processId)
                            .put("cursor", cursor));
                    JSONObject output = view.optJSONObject("output");
                    if (output != null) {
                        cursor = output.optLong("cursor", cursor);
                        JSONArray chunks = output.optJSONArray("chunks");
                        if (chunks != null) {
                            for (int i = 0; i < chunks.length(); i++) {
                                JSONObject chunk = chunks.optJSONObject(i);
                                if (chunk != null) log.append(chunk.optString("text", ""));
                            }
                        }
                    }
                    if (log.length() > 12_000) log.delete(0, log.length() - 12_000);
                    String text = log.toString();
                    runOnUiThread(() -> diagnostics.setText(text));
                    if (!view.optBoolean("running", false)) break;
                    Thread.sleep(500);
                }
                boolean ready = false;
                for (int attempt = 0; attempt < 20; attempt++) {
                    JSONObject state = RootdControlClient.request(this,
                            new JSONObject().put("action", "status"));
                    if ("ready".equals(state.optString("rootd"))) {
                        ready = true;
                        break;
                    }
                    Thread.sleep(250);
                }
                boolean serviceReady = ready;
                runOnUiThread(() -> {
                    status.setText(serviceReady ? "Maintenance service ready"
                            : "Maintenance session ended");
                    button.setEnabled(true);
                });
            } catch (Exception error) {
                String rawMessage = error.getMessage() == null ? error.toString() : error.getMessage();
                String statusMessage;
                if (rawMessage.contains("already attempted")) {
                    statusMessage = "This boot already has a maintenance session attempt. Reboot before retrying.";
                } else {
                    statusMessage = "Maintenance service unavailable.";
                }
                String detail = log + "\n" + rawMessage;
                runOnUiThread(() -> {
                    status.setText(statusMessage);
                    diagnostics.setText(detail);
                    button.setEnabled(true);
                });
            }
        }, "mira-rootd-start").start();
    }

    private void requestScreenCapture() {
        if (!MiraNodeService.isRunning()) MiraNodeService.start(this);
        MediaProjectionManager manager = (MediaProjectionManager) getSystemService(MEDIA_PROJECTION_SERVICE);
        startActivityForResult(manager.createScreenCaptureIntent(), REQUEST_CAPTURE);
    }

    @Override protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQUEST_CAPTURE) {
            if (resultCode == RESULT_OK && data != null) {
                MiraNodeService.grantProjection(this, resultCode, data);
                Toast.makeText(this, "Screen capture granted for this service session", Toast.LENGTH_LONG).show();
            } else {
                Toast.makeText(this, "Screen capture was not granted", Toast.LENGTH_LONG).show();
            }
        }
    }

    private void requestAllFilesAccess() {
        if (Build.VERSION.SDK_INT < 30) {
            Toast.makeText(this, "Not required on this Android version", Toast.LENGTH_LONG).show();
            return;
        }
        Intent intent = new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                Uri.parse("package:" + getPackageName()));
        startActivity(intent);
    }

    private void requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[] {Manifest.permission.POST_NOTIFICATIONS}, 1002);
        }
    }

    private void updateStatus() {
        if (!MiraNodeService.isRunning()) {
            statusView.setText(NodeConfig.isUserStopped(this)
                    ? "Status: Stopped by user"
                    : "Status: Service is not running. Tap Save and start. Android may have blocked background startup.");
            return;
        }
        SharedPreferences prefs = getSharedPreferences(NodeConfig.PREFS, MODE_PRIVATE);
        String status = prefs.getString(NodeConfig.KEY_STATUS, "Stopped");
        String mode = prefs.getString(NodeConfig.KEY_EFFECTIVE_MODE, "none");
        if (mode.equals("shell")) {
            WirelessShell shell = MiraNodeService.shell();
            statusView.setText("Status: " + status + "\nADB Shell: "
                    + (shell == null ? "Starting…" : shell.description())
                    + "\nUnicode text via accessibility: "
                    + (MiraAccessibilityService.isConnected() ? "ready" : "not connected"));
            return;
        }
        if (mode.equals("root")) {
            statusView.setText("Status: " + status + "\nEffective mode: root"
                    + "\nScreen / input: authorized root"
                    + "\nFiles / processes: root access"
                    + "\nNon-root Android permissions are not required in this mode.");
            return;
        }
        statusView.setText("Status: " + status + "\nEffective mode: " + mode
                + "\nAccessibility: " + (MiraAccessibilityService.isConnected() ? "ready" : "permission required")
                + "\nScreen capture: " + (AccessibilityScreenCapture.isReady() ? "ready (on demand)"
                        : ScreenCaptureController.isReady() ? "ready (screen sharing)" : "enable UI control or screen sharing")
                + "\nShared files: " + (Build.VERSION.SDK_INT < 30 || Environment.isExternalStorageManager() ? "ready" : "app sandbox only"));
    }

    private EditText input(LinearLayout content, String title, int inputType) {
        label(content, title);
        EditText value = new EditText(this);
        value.setSingleLine(true);
        value.setInputType(inputType);
        content.addView(value);
        return value;
    }

    private void label(LinearLayout content, String value) {
        TextView label = new TextView(this);
        label.setText(value);
        label.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        label.setPadding(0, dp(10), 0, 0);
        content.addView(label);
    }

    private Button button(LinearLayout content, String label, View.OnClickListener listener) {
        Button button = new Button(this);
        button.setText(label);
        button.setOnClickListener(listener);
        content.addView(button);
        return button;
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
