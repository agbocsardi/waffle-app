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
                    }
                    if let status {
                        Text(status)
                            .font(.caption)
                            .foregroundStyle(Theme.sub)
                            .padding(.horizontal, 20)
                            .padding(.top, 6)
                    }
                }
                .padding(.bottom, 24)
            }
            .background(Theme.paper)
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
        HStack(alignment: .bottom) {
            VStack(alignment: .leading, spacing: 2) {
                Text(Date.now.formatted(Date.FormatStyle(timeZone: preferences.effectiveTimeZone).day().month(.wide)))
                    .font(.caption.weight(.semibold))
                    .textCase(.uppercase)
                    .tracking(0.7)
                    .foregroundStyle(Theme.sub)
                Text(Date.now.formatted(Date.FormatStyle(timeZone: preferences.effectiveTimeZone).weekday(.wide)))
                    .font(.system(size: 31, weight: .bold))
                    .tracking(-0.5)
            }
            Spacer(minLength: 12)
            Button {
                showSettings = true
            } label: {
                Avatar(
                    name: preferences.displayName,
                    colorHex: store.me.colorHex,
                    photoData: preferences.photoData,
                    size: 34
                )
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Settings")
        }
        .padding(.horizontal, 20)
        .padding(.top, 12)
        .padding(.bottom, 8)
    }

    private func newSection(_ today: TodayData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            sectionLabel("New", detail: "\(today.newWaffles.count) to watch")
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 10) {
                    ForEach(today.newWaffles) { waffle in
                        Button {
                            open(waffle.conversationID)
                        } label: {
                            WaffleTile(
                                waffle: waffle,
                                subtitle: groupName(of: waffle),
                                isNew: true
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
                                .foregroundStyle(Theme.sub)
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
                        .buttonStyle(WaffleButtonStyle(kind: .primary))
                    }
                    .padding(.vertical, 11)

                    if turn.id != today.yourTurn.last?.id {
                        Divider().background(Theme.line)
                    }
                }
            }
            .padding(.horizontal, 20)
        }
    }

    private func quietDay(_ today: TodayData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(spacing: 20) {
                WaffleMark()
                VStack(spacing: 6) {
                    Text("All caught up")
                        .font(.title3.weight(.semibold))
                    Text(quietDayDetail(today.nextDue))
                        .font(.callout)
                        .foregroundStyle(Theme.sub)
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
            WaffleMark()
            Text(message)
                .font(.callout)
                .foregroundStyle(Theme.sub)
                .multilineTextAlignment(.center)
            Button("Retry") {
                Task { await store.retry() }
            }
            .buttonStyle(.bordered)
            .buttonBorderShape(.capsule)
            .tint(Theme.ink)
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

    private func sectionLabel(_ title: String, detail: String? = nil) -> some View {
        HStack(alignment: .firstTextBaseline) {
            Text(title).font(.headline)
            Spacer(minLength: 8)
            if let detail {
                Text(detail).font(.caption).foregroundStyle(Theme.sub)
            }
        }
        .padding(.horizontal, 20)
        .padding(.top, 17)
        .padding(.bottom, 9)
    }

    private func quietDayDetail(_ next: NextDue?) -> String {
        guard let next else {
            return "Nothing due this week."
        }
        let day = next.date.formatted(.dateTime.weekday(.wide))
        let names = next.conversations.map(\.title)
        return "Next waffles on \(day)\nwith \(list(names))."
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
