import AppKit
import Combine
import Foundation

final class AppModel: ObservableObject {
    @Published var settings: AppSettings
    @Published private(set) var isRunning = false
    @Published private(set) var agentInstalled = false
    @Published private(set) var agentLoaded = false
    @Published private(set) var cacheSize = "—"
    @Published private(set) var logs = ""
    @Published var lastError: String?
    @Published var infoMessage: String?

    private let daemon = DaemonController()
    private static let lastBuildKey = "ZetflixLastLaunchedBuild"
    private static let serviceInstalledKey = "ZetflixServiceInstalled"
    private var healthTimer: Timer?
    private var cacheTimer: Timer?
    private var healthInFlight = false

    init() {
        settings = AppSettings.load()
        refreshState()
        restartServiceOnUpdateIfNeeded()
        refreshCacheSize()
        refreshLogs()

        let timer = Timer(timeInterval: 2.0, repeats: true) { [weak self] _ in
            self?.pollHealth()
        }
        RunLoop.main.add(timer, forMode: .common)
        healthTimer = timer

        let cache = Timer(timeInterval: 15.0, repeats: true) { [weak self] _ in
            self?.refreshCacheSize()
        }
        RunLoop.main.add(cache, forMode: .common)
        cacheTimer = cache

        pollHealth()
    }

    deinit {
        healthTimer?.invalidate()
        cacheTimer?.invalidate()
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

    private func pollHealth() {
        guard !healthInFlight, let url = URL(string: "http://127.0.0.1:\(settings.port)/health") else {
            return
        }
        healthInFlight = true
        var request = URLRequest(url: url)
        request.timeoutInterval = 1.5
        request.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        URLSession.shared.dataTask(with: request) { [weak self] _, response, _ in
            let ok = (response as? HTTPURLResponse)?.statusCode == 200
            DispatchQueue.main.async {
                guard let self else { return }
                self.healthInFlight = false
                self.isRunning = ok
                self.agentInstalled = self.daemon.isAgentInstalled
                self.agentLoaded = self.daemon.isAgentLoaded
            }
        }.resume()
    }

    func refreshCacheSize() {
        DispatchQueue.global(qos: .utility).async { [weak self] in
            guard let self else { return }
            let bytes = self.daemon.cacheSizeBytes()
            let formatter = ByteCountFormatter()
            formatter.countStyle = .file
            let text = formatter.string(fromByteCount: bytes)
            DispatchQueue.main.async {
                self.cacheSize = text
            }
        }
    }

    func refreshLogs() {
        DispatchQueue.global(qos: .utility).async { [weak self] in
            guard let self else { return }
            let text = self.daemon.tailLog()
            DispatchQueue.main.async {
                self.logs = text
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
            pollHealth()
        }
    }

    func installAgent() {
        settings.save()
        let error = daemon.installAndStart(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil {
            infoMessage = "Service installed and started."
            pollHealth()
        }
    }

    func startDaemon() {
        settings.save()
        let error = daemon.start(settings: settings)
        if error == nil { markServiceInstalled(true) }
        report(error)
        if error == nil { pollHealth() }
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
        if error == nil { pollHealth() }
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
