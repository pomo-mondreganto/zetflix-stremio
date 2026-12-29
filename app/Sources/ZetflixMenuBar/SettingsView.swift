import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @Environment(UpdateManager.self) private var updates

    private let bitrateOptions = ["4M", "6M", "8M", "10M"]

    var body: some View {
        @Bindable var model = model
        Form {
            Section("Service") {
                HStack(spacing: 8) {
                    Circle()
                        .fill(model.isRunning ? Color.green : Color.secondary.opacity(0.5))
                        .frame(width: 9, height: 9)
                    Text(model.statusText)
                    Spacer()
                }

                HStack {
                    Button("Start") { model.startDaemon() }
                    Button("Stop") { model.stopDaemon() }
                        .disabled(!model.isRunning && !model.agentLoaded)
                    Button("Restart") { model.restartDaemon() }
                        .disabled(!model.agentInstalled)
                    Spacer()
                    if model.agentInstalled {
                        Button("Uninstall Service") { model.uninstallAgent() }
                    } else {
                        Button("Install Service") { model.installAgent() }
                    }
                }

                Text("The service runs as a per-user LaunchAgent (background session) and restarts automatically.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section("Stremio Addon") {
                HStack {
                    Button("Open Installer Page") { model.openInstallPage() }
                    Button("Copy Addon URL") { model.copyAddonURL() }
                    Spacer()
                }
                Text(model.addonURL)
                    .font(.caption.monospaced())
                    .textSelection(.enabled)
                    .foregroundStyle(.secondary)
            }

            Section("Network") {
                TextField("Port", value: $model.settings.port, format: .number)
                    .frame(width: 120)
                Toggle("Allow LAN access (bind 0.0.0.0)", isOn: $model.settings.bindLAN)
                Text("Localhost only is recommended. LAN access exposes the proxy to your network without authentication.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section("Streaming Quality") {
                Picker("Encoder", selection: $model.settings.encoder) {
                    Text("H.264 (most compatible)").tag("h264")
                    Text("HEVC / H.265 (≈50% less bandwidth)").tag("hevc")
                }
                Picker("Bitrate", selection: $model.settings.bitrate) {
                    ForEach(bitrateOptions, id: \.self) { option in
                        Text(option).tag(option)
                    }
                }
                Text("HEVC uses VideoToolbox hardware encoding, roughly halves file size/bandwidth at similar quality, and requires a player with HEVC support (Stremio/mpv does). Changing this starts fresh transcode sessions.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section("Cache") {
                HStack {
                    Text("Transcode cache: \(model.cacheSize)")
                    Spacer()
                    Button("Clear Cache") { model.clearCache() }
                }
                Text("Cached HLS sessions live in the system temporary folder and are cleared automatically after the configured TTL.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section("Logs") {
                ScrollView {
                    Text(model.logs.isEmpty ? "No log output yet." : model.logs)
                        .font(.system(size: 10, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .frame(height: 120)
                .background(Color(nsColor: .textBackgroundColor))
                .clipShape(.rect(cornerRadius: 4))
                HStack {
                    Button("Refresh Logs") { model.refreshLogs() }
                    Spacer()
                }
            }

            Section("Updates") {
                HStack {
                    Button("Check for Updates…") { updates.checkForUpdates() }
                    Spacer()
                }
                Text("Updates are delivered via Sparkle from GitHub Releases.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section {
                HStack {
                    Button("Save & Restart") {
                        model.applySettings()
                    }
                    .keyboardShortcut(.defaultAction)
                    Spacer()
                }
                if let info = model.infoMessage {
                    Text(info)
                        .font(.caption)
                        .foregroundStyle(.green)
                }
                if let error = model.lastError {
                    Text(error)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .textSelection(.enabled)
                }
            }
        }
        .formStyle(.grouped)
        .frame(width: 520, height: 680)
        .onAppear {
            model.refreshLogs()
            model.refreshCacheSize()
        }
    }
}
