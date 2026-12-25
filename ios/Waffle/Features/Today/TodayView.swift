import SwiftUI

/// Today, the whole app most days: what came in on top, who I owe a waffle below
/// (`design/sketches/main-loop.html`, `archive-and-android.html`).
struct TodayView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @State private var showSettings = false
    @State private var presentation: MediaPresentation?
    /// A New tile that would not open, said on Today rather than swallowed.
    @State private var status: String?

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    header
                    if let syncError = store.syncError, store.today != nil {
                        syncBanner(syncError)
                    }
                    if !store.pendingUploads.isEmpty {
                        uploadsSection
                    }
                    if let error = store.todayError {
                        failedDay(error)
                    } else if let today = store.today {
                        if today.quiet {
                            quietDay(today)
                        } else {
                            if !today.newWaffles.isEmpty {
                                newSection(today)
                            }
                            if !today.yourTurn.isEmpty {
                                yourTurnSection(today)
                            }
                        }
                    } else if store.isSyncing {
                        ProgressView("Syncing…")
                            .frame(maxWidth: .infinity)
                            .padding(.top, 58)
                    }
                    if let status {
                        Text(status)
                            .font(.caption)
                            .foregroundStyle(Theme.Today.sub)
                            .padding(.horizontal, 20)
                            .padding(.top, 6)
                    }
                }
                .padding(.bottom, 24)
            }
            .refreshable {
                await store.sync()
            }
            .foregroundStyle(Theme.Today.ink)
            .background(Theme.Today.paper)
            .toolbar(.hidden, for: .navigationBar)
        }
        .sheet(isPresented: $showSettings) {
            SettingsView(model: model)
        }
        .fullScreenCover(item: $presentation) { presentation in
            switch presentation {
            case .player(let waffles):
                PlayerView(waffles: waffles)
            case .record(let conversation):
                RecordView(conversation: conversation)
            }
        }
    }

    // MARK: - Sections

    private var header: some View {
        HStack(spacing: 12) {
            Image("SippyWordmark")
                .renderingMode(.template)
                .resizable()
                .scaledToFit()
                .frame(width: 84)
                .foregroundStyle(Theme.Today.moss)
                .accessibilityLabel("Sippy")
            Spacer(minLength: 0)
            VStack(alignment: .trailing, spacing: 2) {
                Text(Date.now.formatted(Date.FormatStyle(timeZone: preferences.effectiveTimeZone).day().month(.wide)))
                    .font(.caption.weight(.semibold))
                    .textCase(.uppercase)
                    .tracking(0.7)
                    .foregroundStyle(Theme.Today.sub)
                Text(Date.now.formatted(Date.FormatStyle(timeZone: preferences.effectiveTimeZone).weekday(.wide)))
                    .font(.headline)
            }
            .multilineTextAlignment(.trailing)
            Button {
                showSettings = true
            } label: {
                Avatar(
                    name: preferences.displayName.isEmpty ? store.me.name : preferences.displayName,
                    colorHex: store.me.colorHex,
                    photoData: preferences.photoData,
                    size: 36
                )
                .frame(width: 44, height: 44)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Settings")
        }
        .padding(.horizontal, 20)
        .padding(.top, 12)
        .padding(.bottom, 8)
    }

    private func syncBanner(_ message: String) -> some View {
        HStack(spacing: 10) {
            Text(message)
                .font(.caption)
                .foregroundStyle(Theme.Today.sub)
                .lineLimit(2)
            Spacer(minLength: 8)
            Button("Retry") {
                Task { await store.sync() }
            }
            .font(.caption.weight(.semibold))
            .tint(Theme.Today.moss)
            .disabled(store.isSyncing)
        }
        .padding(.horizontal, 20)
        .padding(.vertical, 6)
    }

    private var uploadsSection: some View {
        VStack(alignment: .leading, spacing: 8) {
            sectionLabel("Uploads")
            VStack(spacing: 8) {
                ForEach(store.pendingUploads) { job in
                    uploadRow(job)
                }
            }
            .padding(.horizontal, 20)
        }
    }

    private func uploadRow(_ job: UploadItem) -> some View {
        let title = store.conversation(id: job.conversationID)?.title ?? "Check-in"
        return VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(title)
                        .font(.subheadline.weight(.semibold))
                    Text(job.statusLine)
                        .font(.caption)
                        .foregroundStyle(job.state == .failed ? Theme.rec : Theme.Today.sub)
                        .lineLimit(2)
                }
                Spacer(minLength: 8)
                if job.state != .failed && !job.lastError.isEmpty {
                    Button("Retry") {
                        Task { await store.retryUpload(job.id) }
                    }
                    .font(.caption.weight(.semibold))
                    .buttonStyle(.bordered)
                    .buttonBorderShape(.capsule)
                }
                Button(job.state == .failed ? "Dismiss" : "Cancel") {
                    Task { await store.cancelUpload(job.id) }
                }
                .font(.caption)
                .foregroundStyle(Theme.Today.sub)
            }
            if job.totalSteps > 0, job.state != .failed {
                ProgressView(value: job.progressFraction)
                    .tint(Theme.Today.moss)
            }
        }
        .padding(12)
        .background(Theme.Today.raised, in: .rect(cornerRadius: 14))
    }

    private func newSection(_ today: TodayData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            sectionLabel("New", isNew: true, detail: "\(today.newWaffles.count) to watch")
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 10) {
                    ForEach(today.newWaffles) { waffle in
                        Button {
                            open(waffle.conversationID)
                        } label: {
                            WaffleTile(
                                waffle: waffle,
                                subtitle: groupName(of: waffle),
                                isNew: true,
                                ringColor: Theme.Today.honey
                            )
                            .frame(width: 100, height: 142)
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.horizontal, 20)
                .padding(.vertical, 4)
            }
        }
    }

    private func yourTurnSection(_ today: TodayData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            sectionLabel("Your turn")
            VStack(spacing: 0) {
                ForEach(today.yourTurn) { turn in
                    HStack(spacing: 12) {
                        ConversationAvatar(conversation: turn.conversation)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(turn.conversation.title)
                                .font(.subheadline.weight(.semibold))
                            Text(store.subtitle(for: turn))
                                .font(.caption)
                                .foregroundStyle(Theme.Today.sub)
                                // "Already sent · 11:19 pm there" wraps rather
                                // than losing the end of the line.
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 8)
                        Button {
                            presentation = .record(turn.conversation)
                        } label: {
                            HStack(spacing: 6) {
                                Circle().fill(Theme.rec).frame(width: 8, height: 8)
                                Text("Record").font(.footnote.weight(.semibold))
                            }
                            .padding(.horizontal, 13)
                            .padding(.vertical, 8)
                        }
                        .buttonStyle(WaffleButtonStyle(kind: .today))
                    }
                    .padding(.vertical, 11)

                    if turn.id != today.yourTurn.last?.id {
                        Divider().background(Theme.Today.rule)
                    }
                }
            }
            .padding(.horizontal, 20)
        }
    }

    private func quietDay(_ today: TodayData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(spacing: 20) {
                Image("SippyMug")
                    .resizable()
                    .scaledToFit()
                    .frame(width: 114)
                    .rotationEffect(.degrees(-5))
                    .accessibilityHidden(true)
                VStack(spacing: 6) {
                    Text("That’s it for today.")
                        .font(.system(.title, design: .serif))
                        .multilineTextAlignment(.center)
                    Text(quietDayDetail(today.nextDue))
                        .font(.callout)
                        .foregroundStyle(Theme.Today.sub)
                        .multilineTextAlignment(.center)
                }
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 58)
            .padding(.horizontal, 30)

            if !today.recent.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    sectionLabel("Last week", detail: "Rewatch")
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: 10) {
                            ForEach(today.recent) { waffle in
                                Button {
                                    presentation = .player([waffle])
                                } label: {
                                    WaffleTile(
                                        waffle: waffle,
                                        label: waffle.author.id == store.me.id ? "You" : nil,
                                        showsDuration: false,
                                        cornerRadius: 13
                                    )
                                    .frame(width: 62, height: 88)
                                }
                                .buttonStyle(.plain)
                            }
                        }
                        .padding(.horizontal, 20)
                        .padding(.vertical, 4)
                    }
                }
                .padding(.top, 30)
            }
        }
    }

    // MARK: - Helpers

    /// The core could not open the cache or read the day: say so here, with a
    /// way to try again, instead of an empty day or yesterday's waffles.
    private func failedDay(_ message: String) -> some View {
        VStack(spacing: 14) {
            Image(systemName: "arrow.clockwise.circle")
                .font(.largeTitle)
                .foregroundStyle(Theme.Today.moss)
                .accessibilityHidden(true)
            Text(message)
                .font(.callout)
                .foregroundStyle(Theme.Today.sub)
                .multilineTextAlignment(.center)
            Button("Retry") {
                Task { await store.retry() }
            }
            .buttonStyle(.bordered)
            .buttonBorderShape(.capsule)
            .tint(Theme.Today.moss)
        }
        .frame(maxWidth: .infinity)
        .padding(.top, 58)
        .padding(.horizontal, 30)
    }

    /// A New tile opens its conversation's unseen waffles, in the order they
    /// arrived.
    private func open(_ conversationID: Conversation.ID) {
        // Usually read with Today already: the player opens on this tap.
        if let ready = store.readyUnseen(in: conversationID) {
            status = nil
            presentation = .player(ready)
            return
        }
        Task {
            guard let unseen = await store.unseen(in: conversationID) else {
                status = "Couldn't open that one. Try again."
                return
            }
            status = nil
            guard !unseen.isEmpty else { return }
            presentation = .player(unseen)
        }
    }

    private func sectionLabel(_ title: String, isNew: Bool = false, detail: String? = nil) -> some View {
        HStack(alignment: .firstTextBaseline) {
            if isNew {
                Text(title)
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(Theme.Today.onHoney)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 3)
                    .background(Theme.Today.honey, in: .capsule)
            } else {
                Text(title).font(.headline)
            }
            Spacer(minLength: 8)
            if let detail {
                Text(detail).font(.caption).foregroundStyle(Theme.Today.sub)
            }
        }
        .padding(.horizontal, 20)
        .padding(.top, 17)
        .padding(.bottom, 9)
    }

    private func quietDayDetail(_ next: NextDue?) -> String {
        guard let next else {
            return "No check-ins are scheduled yet."
        }
        let day = next.date.formatted(Date.FormatStyle(timeZone: preferences.effectiveTimeZone).weekday(.wide))
        let names = next.conversations.map(\.title)
        return "Next check-in on \(day)\nwith \(list(names))."
    }

    private func list(_ names: [String]) -> String {
        switch names.count {
        case 0: ""
        case 1: names[0]
        default: names.dropLast().joined(separator: ", ") + " and " + (names.last ?? "")
        }
    }

    private func groupName(of waffle: Waffle) -> String? {
        guard let conversation = store.conversation(id: waffle.conversationID),
              conversation.kind == .group else { return nil }
        return conversation.title
    }
}
