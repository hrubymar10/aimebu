import XCTest

/// A Keychain read can wait for the person (macOS asks for access after a rebuild changes the code signature), so the app's UI must
/// reach the pin store only through the off-main calls. These tests record the thread the store is called on.
final class MainThreadTests: XCTestCase {
    /// A store that remembers whether any call arrived on the main thread.
    private final class ThreadSpyStore: PinStore, @unchecked Sendable {
        private let lock = NSLock()
        private var pins: [String: String] = [:]
        private var mainCalls = 0
        private var offMainCalls = 0
        var counts: (main: Int, offMain: Int) { lock.lock(); defer { lock.unlock() }; return (mainCalls, offMainCalls) }
        private func note() { if Thread.isMainThread { mainCalls += 1 } else { offMainCalls += 1 } }
        func fingerprint(for host: String) -> String? { lock.lock(); defer { lock.unlock() }; note(); return pins[host] }
        func save(_ fingerprint: String, for host: String) { lock.lock(); note(); pins[host] = fingerprint; lock.unlock() }
        func remove(host: String) { lock.lock(); note(); pins[host] = nil; lock.unlock() }
    }

    @MainActor
    func testOffMainRunsTheWorkOnABackgroundThread() async {
        XCTAssertTrue(Thread.isMainThread)
        let onMain = await OffMain.run { Thread.isMainThread }
        XCTAssertFalse(onMain)
        let value = await OffMain.run { 6 * 7 }
        XCTAssertEqual(value, 42)
    }

    @MainActor
    func testPinCallsNeverTouchTheStoreOnTheMainThread() async {
        let store = ThreadSpyStore()
        let policy = PinPolicy(store: store)
        XCTAssertTrue(Thread.isMainThread)
        let before = await policy.pinnedOffMain(host: "Host")
        XCTAssertNil(before)
        await policy.pinOffMain(host: "Host", fingerprint: "AA:BB")
        let after = await policy.pinnedOffMain(host: "host")
        XCTAssertEqual(after, "AA:BB", "hosts still compare case-insensitively")
        await policy.resetOffMain(host: "HOST")
        let gone = await policy.pinnedOffMain(host: "host")
        XCTAssertNil(gone)
        let counts = store.counts
        XCTAssertEqual(counts.main, 0, "the store was called on the main thread")
        XCTAssertEqual(counts.offMain, 5)
    }

    @MainActor
    func testAnAnswerForAChallengeThatIsNotServerTrustReturnsEarlyWithoutTouchingTheStore() async {
        let store = ThreadSpyStore()
        let policy = PinPolicy(store: store)
        let space = URLProtectionSpace(host: "host", port: 443, protocol: "https", realm: nil,
                                       authenticationMethod: NSURLAuthenticationMethodHTTPBasic)
        let challenge = URLAuthenticationChallenge(protectionSpace: space, proposedCredential: nil, previousFailureCount: 0,
                                                   failureResponse: nil, error: nil, sender: ChallengeSender())
        let answer = await policy.answerOffMain(challenge)
        XCTAssertEqual(answer.disposition, .performDefaultHandling)
        XCTAssertNil(answer.decision)
        XCTAssertEqual(answer.host, "host")
        XCTAssertEqual(store.counts.main, 0)
    }

    private final class ChallengeSender: NSObject, URLAuthenticationChallengeSender {
        func use(_ credential: URLCredential, for challenge: URLAuthenticationChallenge) {}
        func continueWithoutCredential(for challenge: URLAuthenticationChallenge) {}
        func cancel(_ challenge: URLAuthenticationChallenge) {}
    }

    /// The sound player's bundle: the test target's own, which bundles no wav files, so the queued work proves itself by counting
    /// its runs instead of by playing anything.
    private func soundPlayer() -> SoundPlayer { SoundPlayer(bundle: Bundle(for: SoundPlayer.self)) }

    @MainActor
    func testTheSoundWorkRunsOffTheMainThread() async {
        let player = soundPlayer()
        XCTAssertTrue(Thread.isMainThread)
        player.play(soundID: "builtin:chime", volume: 70)
        // The queue is serial: what play enqueued ran before this probe, which also proves the handler's call returned without waiting.
        let ran = await withCheckedContinuation { (continuation: CheckedContinuation<(Int, Bool), Never>) in
            player.queue.async { continuation.resume(returning: (player.starts, Thread.isMainThread)) }
        }
        XCTAssertEqual(ran.0, 1, "play() queued its work")
        XCTAssertFalse(ran.1, "the sound playback was prepared or started on the main thread")
    }

    func testTheUpdateAlertButtonsMapToChoices() {
        XCTAssertEqual(UpdateChoice(modalResponse: 1000), .openReleasePage)
        XCTAssertEqual(UpdateChoice(modalResponse: 1001), .later)
        XCTAssertEqual(UpdateChoice(modalResponse: 1002), .skipVersion)
        XCTAssertEqual(UpdateChoice(modalResponse: 0), .later, "a sheet that closed without a button is Later")
        XCTAssertEqual(UpdateChoice(modalResponse: -1), .later)
    }

    func testTheCrashReportPromptMapsOnlyTheFirstButtonToAllow() {
        XCTAssertEqual(SentryConsent(modalResponse: 1000), .allowed)
        XCTAssertEqual(SentryConsent(modalResponse: 1001), .denied)
        XCTAssertEqual(SentryConsent(modalResponse: 0), .denied, "no answer is a denial")
        XCTAssertEqual(SentryConsent(modalResponse: 1002), .denied)
    }
}
