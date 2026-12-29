import AppKit
import Foundation
import Observation

@MainActor
@Observable
final class AppModel {
    var settings: AppSettings
    private(set) var isRunning = false
    private(set) var agentInstalled = false
    private(set) var agentLoaded = false
    private(set) var cacheSize = "—"
    private(set) var logs = ""
    var lastError: String?
    var infoMessage: String?

    private let daemon = DaemonController()
    private static let lastBuildKey = "ZetflixLastLaunchedBuild"
    private static let serviceInstalledKey = "ZetflixServiceInstalled"

    init() {
        settings = AppSettings.load()
        refreshState()
        restartServiceOnUpdateIfNeeded()
        refreshCacheSize()
        refreshLogs()

        Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { return }
                await self.pollHealth()
                try? await Task.sleep(for: .seconds(2))
            }
        }
        Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { return }
                self.refreshCacheSize()
                try? await Task.sleep(for: .seconds(15))
            }
        }
        Task { [weak self] in
            await self?.pollHealth()
        }
    }

    private func restartServiceOnUpdateIfNeeded() {
        let currentBuild = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? ""
        let lastBuild = UserDefaults.standard.string(forKey: Self.lastBuildKey)
        let previouslyInstalled = UserDefaults.standard.bool(forKey: Self.serviceInstalledKey)
        let installedNow = daemon.isAgentInstalled

        UserDefaults.standard.set(currentBuild, forKey: Self.lastBuildKey)
        if previouslyInstalled || installedNow {
            UserDefaults.standard.set(true, forKey: Self.serviceInstalledKey)
        }

        guard let lastBuild, lastBuild != currentBuild else { return }
        guard previouslyInstalled || installedNow else { return }

        let error = daemon.installAndStart(settings: settings)
        refreshState()
        if let error {
            lastError = "Could not restart service after update: \(error)"
        } else {
            infoMessage = "Service restarted for updated version."
        }
    }

    private func markServiceInstalled(_ installed: Bool) {
        UserDefaults.standard.set(installed, forKey: Self.serviceInstalledKey)
    }

    var statusText: String {
        if isRunning {
            return "Running on port \(settings.port)"
        }
        if agentLoaded {
            return "Starting…"
        }
        if agentInstalled {
            return "Stopped"
        }
        return "Not installed"
    }

    var addonURL: String {
        "http://127.0.0.1:\(settings.port)/manifest.json"
    }

    private func refreshState() {
        agentInstalled = daemon.isAgentInstalled
        agentLoaded = daemon.isAgentLoaded
    }

    private func pollHealth() async {
        guard let url = URL(string: "http://127.0.0.1:\(settings.port)/health") else {
            return
        }
        var request = URLRequest(url: url)
        request.timeoutInterval = 1.5
        request.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        let ok: Bool
        do {
            let (_, response) = try await URLSession.shared.data(for: request)
            ok = (response as? HTTPURLResponse)?.statusCode == 200
        } catch {
            ok = false
        }
        isRunning = ok
        agentInstalled = daemon.isAgentInstalled
        agentLoaded = daemon.isAgentLoaded
    }

    func refreshCacheSize() {
        let daemon = daemon
        Task.detached(priority: .utility) { [weak self] in
            let text = ByteCountFormatter.string(
                fromByteCount: daemon.cacheSizeBytes(),
                countStyle: .file
            )
            await MainActor.run {
                self?.cacheSize = text
            }
        }
    }

    func refreshLogs() {
        let daemon = daemon
        Task.detached(priority: .utility) { [weak self] in
            let text = daemon.tailLog()
            await MainActor.run {
                self?.logs = text
            }
        }
    }

    private func report(_ error: String?) {
        lastError = error
        infoMessage = nil
        refreshState()
        refreshLogs()
    }

    func applySettings() {
        guard (1...65535).contains(settings.port) else {
            lastError = "Port must be between 1 and 65535."
            return
        }
        settings.save()
        let error = daemon.installAndStart(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil {
            infoMessage = "Settings applied; daemon restarted."
            Task { await pollHealth() }
        }
    }

    func installAgent() {
        settings.save()
        let error = daemon.installAndStart(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil {
            infoMessage = "Service installed and started."
            Task { await pollHealth() }
        }
    }

    func startDaemon() {
        settings.save()
        let error = daemon.start(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil { Task { await pollHealth() } }
    }

    func stopDaemon() {
        let error = daemon.stop()
        report(error)
        if error == nil {
            isRunning = false
            infoMessage = "Daemon stopped."
        }
    }

    func restartDaemon() {
        settings.save()
        let error = daemon.restart(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil { Task { await pollHealth() } }
    }

    func toggleDaemon() {
        if isRunning || agentLoaded {
            stopDaemon()
        } else {
            startDaemon()
        }
    }

    func uninstallAgent() {
        let error = daemon.uninstallAgent()
        if error == nil { markServiceInstalled(false) }
        report(error)
        if error == nil {
            isRunning = false
            infoMessage = "Service uninstalled."
        }
    }

    func clearCache() {
        let wasInstalled = daemon.isAgentInstalled
        var error = daemon.stop()
        if error != nil {
            lastError = error
            return
        }
        error = daemon.clearCache()
        if error == nil && wasInstalled {
            error = daemon.installAndStart(settings: settings)
        }
        report(error)
        if error == nil {
            infoMessage = "Cache cleared."
            refreshCacheSize()
        }
    }

    func openInstallPage() {
        daemon.openInstallPage(port: settings.port)
    }

    func copyAddonURL() {
        daemon.copyAddonURL(port: settings.port)
        infoMessage = "Addon URL copied to clipboard."
        lastError = nil
    }
}
