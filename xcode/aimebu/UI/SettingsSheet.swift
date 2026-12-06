import SwiftUI

/// The shell's own settings: the server, its pinned certificate, and forgetting both. The page's Settings are separate (Cmd+,).
struct SettingsSheet: View {
    @ObservedObject var model: AppModel
    @State private var pinned: String?
    #if os(macOS)
    @AppStorage(UpdateCheckSettings.enabledKey) private var checkForUpdates = true
    @ObservedObject private var reports = SentryReporter.shared
    #endif

    var body: some View {
        NavigationStack {
            Form {
                Section("Server") {
                    if let url = model.serverURL { Text(url.absoluteString).textSelection(.enabled) }
                    ConnectForm(model: model) { model.showSettings = false }
                }
                #if os(macOS)
                Section {
                    Toggle("Check for updates at launch", isOn: $checkForUpdates)
                } header: {
                    Text("Updates")
                } footer: {
                    Text("Asks GitHub for the list of aimebu releases and offers a Homebrew command for a cask install or the release page otherwise. Nothing is downloaded or installed, and nothing about you or your server is sent.")
                }
                if reports.isAvailable {
                    Section {
                        Toggle("Send crash reports", isOn: Binding(get: { reports.consent == .allowed }, set: { reports.setAllowed($0) }))
                    } header: {
                        Text("Crash reports")
                    } footer: {
                        Text("Crash and error details and the app version go to the aimebu maintainers' Sentry. Your messages are never sent, and your server's address is removed.")
                    }
                }
                #endif
                if let host = model.host {
                    Section("Pinned certificate") {
                        if let pinned {
                            Text(pinned).font(.system(.footnote, design: .monospaced)).textSelection(.enabled)
                            Button("Reset pin for \(host)", role: .destructive) {
                                self.pinned = nil
                                Task {
                                    await model.pins.resetOffMain(host: host)
                                    model.reload()
                                }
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
        .task { await refresh() }
        .onChange(of: model.serverURL) { _, _ in Task { await refresh() } }
        #if os(macOS)
        .frame(minWidth: 460, minHeight: 420)
        #endif
    }

    /// The pin is read from the Keychain off the main thread (a Keychain access prompt must not freeze the sheet).
    private func refresh() async {
        guard let host = model.host else { pinned = nil; return }
        pinned = await model.pins.pinnedOffMain(host: host)
    }
}
