import Foundation

struct AppSettings: Codable, Equatable {
    var port: Int = 7077
    var bindLAN: Bool = false
    var encoder: String = "hevc" // "h264" or "hevc"
    var bitrate: String = "4M"

    static let defaultsKey = "ZetflixAppSettings"

    static func load() -> AppSettings {
        guard
            let data = UserDefaults.standard.data(forKey: defaultsKey),
            let decoded = try? JSONDecoder().decode(AppSettings.self, from: data)
        else {
            return AppSettings()
        }
        return decoded
    }

    func save() {
        if let data = try? JSONEncoder().encode(self) {
            UserDefaults.standard.set(data, forKey: AppSettings.defaultsKey)
        }
    }
}

struct DaemonPaths {
    let daemonDir: URL
    let node: URL
    let serverJS: URL
    let ffmpeg: URL
    let workingDirectory: URL

    static func current() -> DaemonPaths? {
        guard let resourceURL = Bundle.main.resourceURL else { return nil }
        let daemon = resourceURL.appendingPathComponent("daemon", isDirectory: true)
        let fm = FileManager.default
        guard
            fm.fileExists(atPath: daemon.appendingPathComponent("node").path),
            fm.fileExists(atPath: daemon.appendingPathComponent("src/server.js").path),
            fm.fileExists(atPath: daemon.appendingPathComponent("ffmpeg").path)
        else {
            return nil
        }
        return DaemonPaths(
            daemonDir: daemon,
            node: daemon.appendingPathComponent("node"),
            serverJS: daemon.appendingPathComponent("src/server.js"),
            ffmpeg: daemon.appendingPathComponent("ffmpeg"),
            workingDirectory: daemon
        )
    }
}
