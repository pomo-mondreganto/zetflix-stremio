import Foundation

struct AppSettings: Codable, Equatable, Sendable {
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

struct DaemonPaths: Sendable {
    let daemonDir: URL
    let binary: URL
    let ffmpeg: URL
    let workingDirectory: URL

    static func current() -> DaemonPaths? {
        guard let resourceURL = Bundle.main.resourceURL else { return nil }
        let daemon = resourceURL.appendingPathComponent("daemon", isDirectory: true)
        let fm = FileManager.default
        let binary = daemon.appendingPathComponent("zetflix-daemon")
        let ffmpeg = daemon.appendingPathComponent("ffmpeg")
        guard
            fm.isExecutableFile(atPath: binary.path),
            fm.isExecutableFile(atPath: ffmpeg.path)
        else {
            return nil
        }
        return DaemonPaths(
            daemonDir: daemon,
            binary: binary,
            ffmpeg: ffmpeg,
            workingDirectory: daemon
        )
    }
}
