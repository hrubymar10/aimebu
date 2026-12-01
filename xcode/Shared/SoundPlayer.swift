import AVFoundation
import Foundation

/// Plays the notification sound the page picked (`builtin:chime|ding|beep|knock`, bundled in Resources/); an uploaded sound or an
/// unknown name plays the chime.
final class SoundPlayer {
    private static let builtin: Set<String> = ["chime", "ding", "beep", "knock"]
    private var player: AVAudioPlayer?

    static func resourceName(for soundID: String?) -> String {
        guard let soundID, soundID.hasPrefix("builtin:") else { return "chime" }
        let name = String(soundID.dropFirst("builtin:".count))
        return builtin.contains(name) ? name : "chime"
    }

    /// `volume` is the page's 0...100.
    static func level(for volume: Double?) -> Float {
        Float(max(0, min(100, volume ?? 70)) / 100)
    }

    func play(soundID: String?, volume: Double?) {
        guard let url = Bundle.main.url(forResource: Self.resourceName(for: soundID), withExtension: "wav") else { return }
        #if os(iOS)
        try? AVAudioSession.sharedInstance().setCategory(.ambient)
        #endif
        guard let player = try? AVAudioPlayer(contentsOf: url) else { return }
        player.volume = Self.level(for: volume)
        player.prepareToPlay()
        player.play()
        self.player = player
    }
}
