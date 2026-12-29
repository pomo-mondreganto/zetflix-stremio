import SwiftUI

@main
struct ZetflixApp: App {
    @State private var model = AppModel()
    @State private var updates = UpdateManager()

    var body: some Scene {
        MenuBarExtra {
            MenuContentView()
                .environment(model)
                .environment(updates)
        } label: {
            Image(systemName: model.isRunning ? "play.circle.fill" : "stop.circle")
                .accessibilityLabel("Zetflix")
        }
        .menuBarExtraStyle(.menu)

        Window("Zetflix Settings", id: "settings") {
            SettingsView()
                .environment(model)
                .environment(updates)
        }
        .windowResizability(.contentSize)
        .defaultSize(width: 520, height: 680)
    }
}
