import SwiftUI

/// Asks for the server address, checks that an aimebu answers there, and (over https) shows the certificate's fingerprint for the
/// person to confirm before it is pinned. Used by the first run and by Settings.
struct ConnectForm: View {
    @ObservedObject var model: AppModel
    var onConnected: () -> Void = {}

    private enum Step: Equatable {
        case editing
        case checking
        case confirming(url: URL, fingerprint: String)
    }

    @State private var address = ""
    @State private var step: Step = .editing
    @State private var problem: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            TextField("https://aimebu.example:9996", text: $address)
                .textFieldStyle(.roundedBorder)
                .autocorrectionDisabled()
                #if os(iOS)
                .textInputAutocapitalization(.never)
                .keyboardType(.URL)
                #endif
                .disabled(step != .editing)
                .onSubmit { Task { await check() } }
                .accessibilityIdentifier("server-address")
            if case .confirming(let url, let fingerprint) = step {
                confirmation(url: url, fingerprint: fingerprint)
            } else {
                Button(step == .checking ? "Checking…" : "Connect") { Task { await check() } }
                    .buttonStyle(.borderedProminent)
                    .disabled(step == .checking || address.trimmingCharacters(in: .whitespaces).isEmpty)
                    .accessibilityIdentifier("server-connect")
            }
            if let problem {
                Text(problem).foregroundStyle(.red).font(.callout).fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("server-problem")
            }
        }
        .onAppear { if address.isEmpty { address = model.serverURL?.absoluteString ?? "" } }
    }

    private func confirmation(url: URL, fingerprint: String) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("First connection to \(url.host ?? "this server")").font(.headline)
            Text("Check that this SHA-256 fingerprint is your server's certificate (for example with `openssl x509 -noout -fingerprint -sha256 -in cert.pem` on the server). Once you trust it, the app only connects when the server shows this certificate.")
                .font(.callout)
            Text(fingerprint).font(.system(.footnote, design: .monospaced)).textSelection(.enabled)
                .accessibilityIdentifier("server-fingerprint")
            HStack {
                Button("Trust and pin") {
                    Task {
                        if let host = ServerURL.pinKey(url) { await model.pins.pinOffMain(host: host, fingerprint: fingerprint) }
                        await check()
                    }
                }
                .buttonStyle(.borderedProminent)
                .accessibilityIdentifier("server-trust")
                Button("Cancel", role: .cancel) { step = .editing }
            }
        }
    }

    private func check() async {
        problem = nil
        let url: URL
        do { url = try ServerURL.normalize(address) } catch {
            problem = error.localizedDescription
            return
        }
        address = url.absoluteString
        step = .checking
        let result = await ServerPreflight(policy: model.pins).run(base: url)
        switch result {
        case .ok:
            step = .editing
            model.connect(to: url)
            onConnected()
        case .needsConfirmation(let fingerprint):
            step = .confirming(url: url, fingerprint: fingerprint)
        case .mismatch(let expected, let actual):
            step = .editing
            problem = PinPolicy.message(for: .mismatch(expected: expected, actual: actual), host: url.host ?? "the server")
        case .failed(let message):
            step = .editing
            problem = message
        }
    }
}
