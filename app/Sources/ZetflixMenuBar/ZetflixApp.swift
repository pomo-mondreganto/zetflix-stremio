import SwiftUI

@main
struct ZetflixApp: App {
    @StateObject private var model = AppModel()
    @StateObject private var updates = UpdateManager()

    var body: some Scene {
        MenuBarExtra {
            MenuContentView()
                .environmentObject(model)
                .environmentObject(updates)
        } label: {
            Image(systemName: model.isRunning ? "play.circle.fill" : "stop.circle")
                .accessibilityLabel("Zetflix")
        }
        .menuBarExtraStyle(.menu)

        Window("Zetflix Settings", id: "settings") {
            SettingsView()
                .environmentObject(model)
                .environmentObject(updates)
        }
        .windowResizability(.contentSize)
        .defaultSize(width: 520, height: 680)
    }
}
