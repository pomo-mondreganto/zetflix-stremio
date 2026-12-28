import AppKit
import Foundation
import Sparkle

final class UpdateManager: NSObject, ObservableObject {
    private var controller: SPUStandardUpdaterController!
    private var configured = false

    override init() {
        super.init()
        let feed = Bundle.main.object(forInfoDictionaryKey: "SUFeedURL") as? String ?? ""
        configured = !feed.isEmpty && !feed.contains("OWNER/REPO") && !feed.contains("REPLACE")
        controller = SPUStandardUpdaterController(
            startingUpdater: configured,
            updaterDelegate: nil,
            userDriverDelegate: nil
        )
    }

    func checkForUpdates() {
        guard configured else {
            let alert = NSAlert()
            alert.messageText = "Updates are not configured"
            alert.informativeText = "Build the app with GITHUB_REPOSITORY=owner/repo so Sparkle points at your GitHub Releases feed."
            alert.runModal()
            return
        }
        controller.checkForUpdates(nil)
    }
}
