import AppKit
import SwiftUI

struct MenuContentView: View {
    @Environment(AppModel.self) private var model
    @Environment(UpdateManager.self) private var updates
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        Text(model.statusText)

        if let error = model.lastError {
            Text(error)
                .foregroundStyle(.red)
        }

        Divider()

        Button("Open Installer Page") { model.openInstallPage() }
        Button("Copy Addon URL") { model.copyAddonURL() }

        Divider()

        if model.isRunning || model.agentLoaded {
            Button("Stop Daemon") { model.stopDaemon() }
        } else {
            Button("Start Daemon") { model.startDaemon() }
        }
        Button("Restart Daemon") { model.restartDaemon() }

        Button("Settings…") {
            openWindow(id: "settings")
            NSApp.activate(ignoringOtherApps: true)
        }

        Divider()

        Button("Check for Updates…") { updates.checkForUpdates() }

        Divider()

        Button("Quit Zetflix") {
            NSApplication.shared.terminate(nil)
        }
        .keyboardShortcut("q")
    }
}
