import AVFoundation
import Foundation

/// Plays the notification sound the page picked (`builtin:chime|ding|beep|knock`, bundled in Resources/); an uploaded sound or an
/// unknown name plays the chime.
/// The playback is prepared and started on `queue`, never on the main thread: `AVAudioPlayer.play()` waits for the audio device to
/// start (an AudioQueue start), and the web view's script-message handler calls `play` on the main thread — starting it there froze
/// the window. `queue` is serial, so a second `play` while one plays replaces it: the newer sound stops the older one, because the
/// latest notification is the one the person should hear. The player is kept in `self` (which the web view shell holds) for the whole
/// playback; the queue is the only thing that touches the state, hence `@unchecked Sendable`.
final class SoundPlayer: @unchecked Sendable {
    private static let builtin: Set<String> = ["chime", "ding", "beep", "knock"]
    /// The bundle the sounds are read from; the tests pass their own, which bundles no wav files, so a test run starts no audio device.
    private let bundle: Bundle
    /// Moves the work off the main thread and orders a replace after the start it follows.
    let queue: DispatchQueue
    private var player: AVAudioPlayer?
    /// How many times the queued work ran; the tests read it to prove `play` dispatched. Only `queue` touches it.
    private(set) var starts = 0

    init(bundle: Bundle = .main) {
        self.bundle = bundle
        queue = DispatchQueue(label: "app.soundplayer", qos: .userInitiated)
    }

    static func resourceName(for soundID: String?) -> String {
        guard let soundID, soundID.hasPrefix("builtin:") else { return "chime" }
        let name = String(soundID.dropFirst("builtin:".count))
        return builtin.contains(name) ? name : "chime"
    }

    /// `volume` is the page's 0...100.
    static func level(for volume: Double?) -> Float {
        Float(max(0, min(100, volume ?? 70)) / 100)
    }

    /// Called on the main thread (the web view's script-message handler): it only hops to `queue` and returns at once.
    func play(soundID: String?, volume: Double?) {
        queue.async { self.start(soundID: soundID, volume: Self.level(for: volume)) }
    }

    /// Runs on `queue` only. A replace stops the previous sound before the new one starts: `stop` then `player = nil` releases it, so the
/// old sound does not keep playing while the new `play()` waits for the device, and a new sound that fails to load does not leave the
/// old one playing either.
    private func start(soundID: String?, volume: Float) {
        assert(!Thread.isMainThread, "the sound playback must not be prepared or started on the main thread")
        starts += 1
        player?.stop()
        player = nil
        guard let url = bundle.url(forResource: Self.resourceName(for: soundID), withExtension: "wav") else { return }
        #if os(iOS)
        try? AVAudioSession.sharedInstance().setCategory(.ambient)
        #endif
        guard let player = try? AVAudioPlayer(contentsOf: url) else { return }
        player.volume = volume
        player.prepareToPlay()
        player.play()
        self.player = player
    }
}
