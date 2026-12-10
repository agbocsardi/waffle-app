import SwiftUI

/// Today, the whole app most days: what came in on top, who I owe a waffle below
/// (`design/sketches/main-loop.html`, `archive-and-android.html`).
struct TodayView: View {
    let model: AuthModel
    @Environment(SampleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @State private var showSettings = false
    @State private var presentation: MediaPresentation?

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    header
                    if store.isQuietDay {
                        quietDay
                    } else {
                        if !store.newWaffles.isEmpty {
                            newSection
                        }
                        if !store.yourTurn.isEmpty {
                            yourTurnSection
                        }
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

    private var newSection: some View {
        VStack(alignment: .leading, spacing: 0) {
            sectionLabel("New", detail: "\(store.newWaffles.count) to watch")
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 10) {
                    ForEach(store.newWaffles) { waffle in
                        Button {
                            presentation = .player(
                                store.newWaffles.filter { $0.conversationID == waffle.conversationID }
                            )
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

    private var yourTurnSection: some View {
        VStack(alignment: .leading, spacing: 0) {
            sectionLabel("Your turn")
            VStack(spacing: 0) {
                ForEach(store.yourTurn) { conversation in
                    HStack(spacing: 12) {
                        ConversationAvatar(conversation: conversation)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(conversation.title)
                                .font(.subheadline.weight(.semibold))
                            Text(store.subtitle(for: conversation))
                                .font(.caption)
                                .foregroundStyle(Theme.sub)
                                // "Already sent · 11:19 pm there" wraps rather
                                // than losing the end of the line.
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 8)
                        Button {
                            presentation = .record(conversation)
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

                    if conversation.id != store.yourTurn.last?.id {
                        Divider().background(Theme.line)
                    }
                }
            }
            .padding(.horizontal, 20)
        }
    }

    private var quietDay: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(spacing: 20) {
                WaffleMark()
                VStack(spacing: 6) {
                    Text("All caught up")
                        .font(.title3.weight(.semibold))
                    Text(quietDayDetail)
                        .font(.callout)
                        .foregroundStyle(Theme.sub)
                        .multilineTextAlignment(.center)
                }
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 58)
            .padding(.horizontal, 30)

            let recent = store.recentWaffles()
            if !recent.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    sectionLabel("Last week", detail: "Rewatch")
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: 10) {
                            ForEach(recent) { waffle in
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

    private var quietDayDetail: String {
        guard let next = store.nextDue else {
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
