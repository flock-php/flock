import FlockKit
import SwiftUI

/// The panes of the Settings window, in sidebar order.
enum SettingsPane: String, CaseIterable, Identifiable {
    case general, sites, php, node, services, mail, dumps, debugger, ai, about

    var id: String { rawValue }

    var title: String {
        switch self {
        case .general: String(localized: "general.title")
        case .sites: String(localized: "settings.pane.sites")
        case .php: "PHP"
        case .node: "Node"
        case .services: String(localized: "settings.pane.services")
        case .mail: String(localized: "services.category.mail")
        case .dumps: String(localized: "menu.dumps")
        case .debugger: String(localized: "settings.pane.debugger")
        case .ai: String(localized: "settings.pane.ai")
        case .about: String(localized: "settings.pane.about")
        }
    }

    var symbol: String {
        switch self {
        case .general: "gearshape.fill"
        case .sites: "globe"
        case .php: "chevron.left.forwardslash.chevron.right"
        case .node: "hexagon.fill"
        case .services: "server.rack"
        case .mail: "envelope.fill"
        case .dumps: "ladybug.fill"
        case .debugger: "ant.fill"
        case .ai: "sparkles"
        case .about: "info"
        }
    }

    var color: Color {
        switch self {
        case .general: .gray
        case .sites: .blue
        case .php: .indigo
        case .node: .green
        case .services: .orange
        case .mail: .cyan
        case .dumps: .pink
        case .debugger: .red
        case .ai: .purple
        case .about: .secondary
        }
    }
}

/// Settings: a sidebar of panes and the selected pane on the right.
/// A plain HStack instead of NavigationSplitView, which lets the toolbar background
/// bleed under its floating sidebar on current macOS.
struct SettingsWindow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow
    private var pane: SettingsPane {
        get { model.settingsPane }
        nonmutating set { model.settingsPane = newValue }
    }

    var body: some View {
        let store = model.settings

        HStack(spacing: 0) {
            List(selection: Binding<SettingsPane?>(get: { pane }, set: { if let new = $0 { pane = new } })) {
                ForEach(SettingsPane.allCases) { item in
                    Label {
                        Text(item.title)
                    } icon: {
                        SettingsIcon(symbol: item.symbol, color: item.color)
                    }
                    .tag(item)
                    .padding(.vertical, 2)
                    // What needs the daemon can't be opened while it doesn't run.
                    .opacity(isAvailable(item) ? 1 : 0.4)
                    .selectionDisabled(!isAvailable(item))
                }
            }
            .listStyle(.sidebar)
            .frame(width: 200)
            .safeAreaPadding(.top, 38) // clear the traffic lights

            Divider()

            VStack(spacing: 0) {
                // General and About show without the daemon: the way to start it is here then.
                if model.status == nil, !model.needsSetup, isAvailable(pane) {
                    startBar
                }
                content
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                // The daemon's buttons here (Start, Restart) report through the model; "not running"
                // is already what the pane shows.
                SettingsError(message: (store.error == model.error ? nil : store.error) ?? model.actionError) {
                    store.error = nil
                    model.actionError = nil
                }
            }
            .background(Color(nsColor: .windowBackgroundColor))
        }
        .ignoresSafeArea(.container, edges: .top)
        .frame(minWidth: 830, minHeight: 480)
        .task {
            store.isVisible = true
            await store.refresh()
        }
        .onDisappear { store.isVisible = false }
    }

    /// About, and General once Flock is set up (its language, updates and login item don't need
    /// the daemon), also show while the daemon isn't running.
    private func isAvailable(_ item: SettingsPane) -> Bool {
        model.status != nil || item == .about || item == .general && !model.needsSetup
    }

    /// Above a pane that shows without the daemon: that Flock doesn't run, and the button that starts it.
    private var startBar: some View {
        HStack(spacing: 10) {
            LogoMark(mode: model.logoMark, size: 22)
                .foregroundStyle(Color.flockMark)
            Text(model.isOff ? "app.stopped" : "app.not_running")
                .font(.callout.weight(.medium))
            Spacer()
            if model.isRestarting {
                ProgressView().controlSize(.small)
            }
            Button("menu.start_flock") {
                Task { model.isOff ? await model.start() : await model.restart() }
            }
            .buttonStyle(.borderedProminent)
            .disabled(model.isRestarting || model.isUpdating)
        }
        .padding(.horizontal, 20)
        .padding(.vertical, 10)
        .padding(.top, 28) // clear the hidden title bar
        .background(.quaternary.opacity(0.5))
        .overlay(alignment: .bottom) { Divider() }
    }

    /// In place of a pane that needs the daemon: what is the matter, and the way on.
    private func unavailable(_ title: LocalizedStringKey, _ description: String, _ action: LocalizedStringKey, perform: @escaping () -> Void) -> some View {
        VStack(spacing: 10) {
            LogoMark(mode: model.logoMark, size: 56)
                .foregroundStyle(Color.flockMark)
                .padding(.bottom, 6)
            Text(title).font(.title2.weight(.semibold))
            Text(description)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .frame(maxWidth: 360)
            Button(action, action: perform)
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .disabled(model.isRestarting || model.isUpdating)
                .padding(.top, 8)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    @ViewBuilder
    private var content: some View {
        if !isAvailable(pane) {
            if model.needsSetup {
                unavailable("settings.flock_isnt_set_up_yet", String(localized: "settings.set_flock_up_to_run"), "menu.set_up_flock") {
                    openWindow.activating(WindowID.setup)
                }
            } else if model.isOff {
                unavailable("app.stopped", String(localized: "settings.start_daemon_to_change"), "menu.start_flock") {
                    Task { await model.start() }
                }
            } else {
                // Not stopped by the user: say why it doesn't answer, unless that is all there is to say.
                let reason = model.error.flatMap { $0 == String(localized: "app.not_running") ? nil : $0 }
                unavailable("app.not_running", reason ?? String(localized: "settings.start_daemon_to_change"), "menu.start_flock") {
                    Task { await model.restart() }
                }
            }
        } else {
            switch pane {
            case .general: GeneralPane()
            case .sites: SitesPane()
            case .php: PHPPane()
            case .node: NodePane()
            case .services: ServicesPane()
            case .mail: MailPane()
            case .dumps: DumpsPane()
            case .debugger: DebuggerPane()
            case .ai: AIPane()
            case .about: AboutPane()
            }
        }
    }
}
