import AppKit
import Foundation

final class DaemonController {
    let label = "org.zetflix.stremio"
    private let fm = FileManager.default

    var domain: String { "user/\(getuid())" }
    var agentPlistURL: URL {
        fm.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/LaunchAgents/\(label).plist")
    }
    var logURL: URL {
        fm.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/zetflix-stremio.log")
    }
    var errorLogURL: URL {
        fm.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/zetflix-stremio.err.log")
    }
    var cacheDirectory: URL {
        fm.temporaryDirectory.appendingPathComponent("zetflix-stremio-hls", isDirectory: true)
    }

    var isAgentInstalled: Bool {
        fm.fileExists(atPath: agentPlistURL.path)
    }

    var isAgentLoaded: Bool {
        let (status, _) = launchctl(["print", "\(domain)/\(label)"])
        return status == 0
    }

    @discardableResult
    private func launchctl(_ arguments: [String]) -> (Int32, String) {
        run("/bin/launchctl", arguments)
    }

    @discardableResult
    private func run(_ executable: String, _ arguments: [String]) -> (Int32, String) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: executable)
        process.arguments = arguments
        let pipe = Pipe()
        process.standardOutput = pipe
        process.standardError = pipe
        do {
            try process.run()
        } catch {
            return (-1, error.localizedDescription)
        }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return (process.terminationStatus, String(data: data, encoding: .utf8) ?? "")
    }

    private func xmlEscape(_ value: String) -> String {
        value
            .replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
            .replacingOccurrences(of: "\"", with: "&quot;")
    }

    private func plistString(_ settings: AppSettings, paths: DaemonPaths) -> String {
        let host = settings.bindLAN ? "0.0.0.0" : "127.0.0.1"
        let env: [(String, String)] = [
            ("PORT", String(settings.port)),
            ("HOST", host),
            ("ZF_FFMPEG", paths.ffmpeg.path),
            ("ZF_VIDEO_CODEC", settings.encoder),
            ("ZF_VIDEO_BITRATE", settings.bitrate),
            ("ZETFLIX_TZ", "Europe/Moscow"),
            ("NODE_ENV", "production"),
        ]
        let envXML = env
            .map { "<key>\(xmlEscape($0.0))</key><string>\(xmlEscape($0.1))</string>" }
            .joined(separator: "\n            ")

        return """
        <?xml version="1.0" encoding="UTF-8"?>
        <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
        <plist version="1.0">
        <dict>
            <key>Label</key>
            <string>\(label)</string>
            <key>ProgramArguments</key>
            <array>
                <string>\(xmlEscape(paths.node.path))</string>
                <string>\(xmlEscape(paths.serverJS.path))</string>
            </array>
            <key>WorkingDirectory</key>
            <string>\(xmlEscape(paths.workingDirectory.path))</string>
            <key>EnvironmentVariables</key>
            <dict>
                \(envXML)
            </dict>
            <key>RunAtLoad</key>
            <true/>
            <key>KeepAlive</key>
            <true/>
            <key>LimitLoadToSessionType</key>
            <string>Background</string>
            <key>ProcessType</key>
            <string>Standard</string>
            <key>ThrottleInterval</key>
            <integer>5</integer>
            <key>StandardOutPath</key>
            <string>\(xmlEscape(logURL.path))</string>
            <key>StandardErrorPath</key>
            <string>\(xmlEscape(errorLogURL.path))</string>
        </dict>
        </plist>
        """
    }

    /// Writes the LaunchAgent and (re)starts the daemon. Returns an error message on failure.
    func installAndStart(settings: AppSettings) -> String? {
        guard let paths = DaemonPaths.current() else {
            return "Bundled daemon files are missing from the app."
        }
        let logsDir = fm.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs", isDirectory: true)
        try? fm.createDirectory(at: logsDir, withIntermediateDirectories: true)
        try? fm.createDirectory(
            at: agentPlistURL.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )

        do {
            let plist = plistString(settings, paths: paths)
            try plist.write(to: agentPlistURL, atomically: true, encoding: .utf8)
            try fm.setAttributes([.posixPermissions: 0o644], ofItemAtPath: agentPlistURL.path)
        } catch {
            return "Could not write LaunchAgent: \(error.localizedDescription)"
        }

        // Remove any previous job in either domain, then bootstrap into the user domain.
        launchctl(["bootout", "gui/\(getuid())/\(label)"])
        launchctl(["bootout", "\(domain)/\(label)"])
        let (bootStatus, bootOutput) = launchctl(["bootstrap", domain, agentPlistURL.path])
        if bootStatus != 0 {
            // A job that is already loaded can make bootstrap fail; try a kickstart anyway.
            let (kickStatus, kickOutput) = launchctl(["kickstart", "-k", "\(domain)/\(label)"])
            if kickStatus != 0 {
                return "launchctl bootstrap failed: \(bootOutput.isEmpty ? kickOutput : bootOutput)"
            }
        } else {
            launchctl(["kickstart", "-k", "\(domain)/\(label)"])
        }
        return nil
    }

    func stop() -> String? {
        if isAgentLoaded {
            let (status, output) = launchctl(["bootout", "\(domain)/\(label)"])
            if status != 0 {
                return "launchctl bootout failed: \(output)"
            }
        }
        return nil
    }

    func start(settings: AppSettings) -> String? {
        if isAgentInstalled {
            let (status, _) = launchctl(["bootstrap", domain, agentPlistURL.path])
            if status != 0 {
                let (kickStatus, kickOutput) = launchctl(["kickstart", "-k", "\(domain)/\(label)"])
                if kickStatus != 0 { return "Could not start daemon: \(kickOutput)" }
            } else {
                launchctl(["kickstart", "-k", "\(domain)/\(label)"])
            }
            return nil
        }
        return installAndStart(settings: settings)
    }

    func restart(settings: AppSettings) -> String? {
        if isAgentInstalled {
            let (status, output) = launchctl(["kickstart", "-k", "\(domain)/\(label)"])
            if status == 0 { return nil }
            return "Could not restart daemon: \(output)"
        }
        return installAndStart(settings: settings)
    }

    func uninstallAgent() -> String? {
        let stopError = stop()
        do {
            if isAgentInstalled {
                try fm.removeItem(at: agentPlistURL)
            }
        } catch {
            return "Could not remove LaunchAgent: \(error.localizedDescription)"
        }
        return stopError
    }

    func clearCache() -> String? {
        do {
            if fm.fileExists(atPath: cacheDirectory.path) {
                try fm.removeItem(at: cacheDirectory)
            }
            return nil
        } catch {
            return "Could not clear cache: \(error.localizedDescription)"
        }
    }

    func cacheSizeBytes() -> Int64 {
        guard let enumerator = fm.enumerator(
            at: cacheDirectory,
            includingPropertiesForKeys: [.fileSizeKey, .isRegularFileKey],
            options: [.skipsHiddenFiles]
        ) else { return 0 }
        var total: Int64 = 0
        for case let url as URL in enumerator {
            guard
                let values = try? url.resourceValues(forKeys: [.fileSizeKey, .isRegularFileKey]),
                values.isRegularFile == true
            else { continue }
            total += Int64(values.fileSize ?? 0)
        }
        return total
    }

    func tailLog(maxLines: Int = 160) -> String {
        guard let text = try? String(contentsOf: logURL, encoding: .utf8) else { return "" }
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false)
        return lines.suffix(maxLines).joined(separator: "\n")
    }

    func openInstallPage(port: Int) {
        if let url = URL(string: "http://127.0.0.1:\(port)/") {
            NSWorkspace.shared.open(url)
        }
    }

    func copyAddonURL(port: Int) {
        let value = "http://127.0.0.1:\(port)/manifest.json"
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(value, forType: .string)
    }
}
