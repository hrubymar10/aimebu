import SwiftUI

/// The shell's own settings: the server, its pinned certificate, and forgetting both. The page's Settings are separate (Cmd+,).
struct SettingsSheet: View {
    @ObservedObject var model: AppModel
    @State private var pinned: String?

    var body: some View {
        NavigationStack {
            Form {
                Section("Server") {
                    if let url = model.serverURL { Text(url.absoluteString).textSelection(.enabled) }
                    ConnectForm(model: model) { model.showSettings = false }
                }
                if let host = model.host {
                    Section("Pinned certificate") {
                        if let pinned {
                            Text(pinned).font(.system(.footnote, design: .monospaced)).textSelection(.enabled)
                            Button("Reset pin for \(host)", role: .destructive) {
                                model.pins.reset(host: host)
                                self.pinned = nil
                                model.reload()
                            }
                            .accessibilityIdentifier("pin-reset")
                        } else {
                            Text("None. The next connection asks you to confirm the certificate.").foregroundStyle(.secondary)
                        }
                    }
                    Section {
                        Button("Forget this server and sign out", role: .destructive) {
                            Task { await model.forgetServer(); model.showSettings = false }
                        }
                    } footer: {
                        Text("The app never stores your password. Signing in is the web page's own login; its cookie lives in this app's web data and is removed here.")
                    }
                }
            }
            .navigationTitle("Settings")
            #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Close") { model.showSettings = false }.keyboardShortcut(.cancelAction)
                }
            }
        }
        .onAppear { refresh() }
        .onChange(of: model.serverURL) { _, _ in refresh() }
        #if os(macOS)
        .frame(minWidth: 460, minHeight: 420)
        #endif
    }

    private func refresh() { pinned = model.host.flatMap { model.pins.pinned(host: $0) } }
}
