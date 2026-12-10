#if DEBUG
import SwiftUI

/// DEBUG-only spike screen (Settings → Developer): the bundled encrypted demo,
/// decrypted by the core, played as local HLS by AVPlayer, with a scrubber and
/// exact seeks timed using a playback-position proxy, not rendered frames
/// (`spec/media.md` § The spike must prove, item 2).
struct EncryptedPlaybackTestView: View {
    @Environment(\.dismiss) private var dismiss
    @State private var model = EncryptedPlaybackModel()
    @State private var scrub: Double = 0
    @State private var scrubbing = false

    private let seeks: [(label: String, seconds: Double)] = [
        ("0:03", 3), ("0:14", 14), ("0:29", 29), ("0:08", 8),
    ]

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            VStack(spacing: 14) {
                header
                PlayerSurface(player: model.player, fills: false)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(Color.black)
                    .clipShape(.rect(cornerRadius: 12))
                scrubber
                seekButtons
                timings
            }
            .padding(16)
            .foregroundStyle(.white)
        }
        .statusBarHidden()
        .task {
            await model.open()
        }
        .onDisappear {
            model.close()
        }
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: 2) {
                Text("Encrypted playback")
                    .font(.headline)
                Text(model.status)
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.white.opacity(0.7))
            }
            Spacer()
            Button {
                dismiss()
            } label: {
                Image(systemName: "xmark")
                    .font(.body.weight(.semibold))
                    .padding(8)
            }
            .buttonStyle(.plain)
        }
    }

    private var scrubber: some View {
        VStack(spacing: 4) {
            Slider(
                value: $scrub,
                in: 0...max(model.duration, 0.1),
                onEditingChanged: { editing in
                    scrubbing = editing
                    if !editing {
                        let target = min(scrub, model.duration)
                        model.seek(label: Formats.duration(target), to: target)
                    }
                }
            )
            .tint(.white)
            HStack {
                Text(Formats.duration(scrub))
                Spacer()
                Text(Formats.duration(model.duration))
            }
            .font(.caption.monospacedDigit())
            .foregroundStyle(.white.opacity(0.7))
        }
        .onChange(of: model.currentTime) { _, time in
            if !scrubbing {
                scrub = time
            }
        }
    }

    private var seekButtons: some View {
        HStack(spacing: 8) {
            ForEach(seeks, id: \.label) { seek in
                Button(seek.label) {
                    model.seek(label: seek.label, to: seek.seconds)
                }
                .buttonStyle(.bordered)
                .tint(.white)
            }
            Spacer()
            Button {
                model.togglePlayback()
            } label: {
                Image(systemName: model.isPlaying ? "pause.fill" : "play.fill")
            }
            .buttonStyle(.bordered)
            .tint(.white)
        }
    }

    private var timings: some View {
        VStack(alignment: .leading, spacing: 4) {
            if let failed = model.failed {
                Text(failed)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
            HStack(spacing: 16) {
                reading("Open → playback (proxy)", text(model.openMs))
                if let summary = seekSummary {
                    reading("Seek proxy min / median / max", summary)
                }
                reading("Stalls", "\(model.stalls)")
            }
            ScrollView {
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(model.measurements) { measurement in
                        HStack {
                            Text("seek \(measurement.label)")
                            Spacer()
                            Text(String(format: "%.0f ms", measurement.milliseconds))
                        }
                        .font(.caption.monospacedDigit())
                        .foregroundStyle(.white.opacity(0.75))
                    }
                }
            }
            .frame(maxHeight: 160)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func reading(_ label: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: 1) {
            Text(label)
                .font(.caption2)
                .foregroundStyle(.white.opacity(0.55))
            Text(value)
                .font(.callout.monospacedDigit().weight(.semibold))
        }
    }

    private func text(_ milliseconds: Double?) -> String {
        milliseconds.map { String(format: "%.0f ms", $0) } ?? "—"
    }

    /// "min / median / max" over every seek so far, the summary the spec note
    /// quotes.
    private var seekSummary: String? {
        let values = model.measurements.map(\.milliseconds).sorted()
        guard let first = values.first, let last = values.last else { return nil }
        return String(format: "%.0f / %.0f / %.0f ms", first, values[values.count / 2], last)
    }
}

#Preview {
    EncryptedPlaybackTestView()
}
#endif
