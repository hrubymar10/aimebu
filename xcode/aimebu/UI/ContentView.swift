import SwiftUI

struct ContentView: View {
    @ObservedObject var model: AppModel

    var body: some View {
        Group {
            if model.serverURL == nil {
                FirstRunView(model: model)
            } else {
                ZStack {
                    WebShell(model: model)
                        #if os(iOS)
                        .ignoresSafeArea()
                        #endif
                    if case .failed(let message) = model.loadState {
                        LoadFailureOverlay(message: message, onSettings: { model.showSettings = true }, onRetry: { model.reload() })
                    }
                }
            }
        }
        .onAppear { NotificationCoordinator.shared.attach(model: model) }
        .sheet(isPresented: $model.showSettings) { SettingsSheet(model: model) }
        #if os(iOS)
        // Hardware-keyboard shortcuts (the page also handles them when it has the keyboard).
        .background {
            Group {
                Button("Settings") { model.openSettings() }.keyboardShortcut(",", modifiers: .command)
                Button("Server settings") { model.showSettings = true }.keyboardShortcut(",", modifiers: [.command, .shift])
                Button("Close") { Task { _ = await model.closeTopModal() } }.keyboardShortcut("w", modifiers: .command)
            }
            .opacity(0).accessibilityHidden(true)
        }
        #else
        .frame(minWidth: 420, minHeight: 520)
        #endif
    }
}

struct FirstRunView: View {
    @ObservedObject var model: AppModel
    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Connect to aimebu").font(.largeTitle.bold())
            Text("Enter the address of your aimebu server. Signing in happens on the server's own page; this app never stores your password.")
                .foregroundStyle(.secondary)
            ConnectForm(model: model)
            Spacer()
        }
        .padding(24)
        .frame(maxWidth: 520)
    }
}

struct LoadFailureOverlay: View {
    let message: String
    let onSettings: () -> Void
    let onRetry: () -> Void

    var body: some View {
        VStack(spacing: 14) {
            Text("Can't reach the server").font(.title2.bold())
            Text(message).multilineTextAlignment(.center).foregroundStyle(.secondary)
                .accessibilityIdentifier("load-error")
            HStack {
                Button("Settings", action: onSettings)
                Button("Retry", action: onRetry).buttonStyle(.borderedProminent)
            }
        }
        .padding(24)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(.background)
    }
}
