import HarborAPI
import HarborKit
import SwiftUI

private enum ManifestSection: Hashable {
    case all
    case loadouts
    case category(Schemas.CatalogCategory)
}

/// Browse the manifest as a two-column card board: move cards right to stow on Snug Harbor, or left to remove.
struct ManifestView: View {
    @Bindable var env: AppEnvironment
    private var manifest: ManifestModel { env.manifest }
    @State private var section: ManifestSection = .all

    var body: some View {
        @Bindable var manifest = env.manifest
        HStack(spacing: 0) {
            List(selection: $section) {
                Label("All supplies", systemImage: "square.grid.2x2")
                    .tag(ManifestSection.all)
                Label("Loadouts", systemImage: "shippingbox.and.arrow.backward")
                    .tag(ManifestSection.loadouts)
                Section("Categories") {
                    ForEach(manifest.categories) { category in
                        Label(category.title, systemImage: Format.categorySymbol(category.id))
                            .badge(category.itemCount)
                            .tag(ManifestSection.category(category.id))
                    }
                }
            }
            .listStyle(.sidebar)
            .frame(width: 210)
            Divider()
            VStack(spacing: 0) {
                if section == .loadouts && manifest.search.isEmpty {
                    LoadoutsList(env: env)
                } else {
                    ManifestBoard(env: env)
                }
                if manifest.hasPendingChanges {
                    Divider()
                    changesBar
                }
            }
        }
        .searchable(text: $manifest.search, prompt: "Search the manifest")
        .toolbar {
            Toggle("Show unavailable", isOn: $manifest.showUnavailable)
        }
        .onChange(of: section) { _, next in
            switch next {
            case .all, .loadouts:
                manifest.category = nil
            case .category(let cat):
                manifest.category = cat
            }
        }
        .task(id: env.store.manifestRevision) { await manifest.load() }
        .overlay {
            if let error = manifest.loadError, manifest.supplies.isEmpty {
                ContentUnavailableView("Manifest unavailable", systemImage: "books.vertical", description: Text(error))
            }
        }
    }

    private var changesBar: some View {
        @Bindable var manifest = env.manifest
        let addCount = manifest.picks.count
        let removeCount = manifest.removals.count
        var parts: [String] = []
        if addCount > 0 {
            parts.append("\(addCount) to add (~\(Format.bytes(manifest.approxPickedBytes)))")
        }
        if removeCount > 0 {
            parts.append("\(removeCount) to remove (frees ~\(Format.bytes(manifest.approxRemovalBytes)))")
        }
        let summary = parts.joined(separator: " · ")
        let names = (manifest.picks.map(\.title) + manifest.removals.map(\.title)).joined(separator: ", ")

        return HStack(spacing: 12) {
            Image(systemName: "arrow.left.arrow.right.circle.fill")
                .foregroundStyle(Color.accentColor)
            VStack(alignment: .leading, spacing: 2) {
                Text(summary).bold()
                Text(names).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if addCount > 0 {
                Picker("Drive", selection: $manifest.targetDockId) {
                    Text("Best fit").tag(String?.none)
                    ForEach(env.store.docks.filter(\.adopted)) { dock in
                        Text(dock.name).tag(Optional(dock.id))
                    }
                }
                .fixedSize()
            }
            Button("Clear") { manifest.clearPicks() }
            Button("Review stow plan…") { env.review(manifest.stowPlanRequest()) }
                .buttonStyle(.borderedProminent)
        }
        .padding(12)
        .background(.bar)
    }
}

/// Two-column card board: Available on the left, On Snug Harbor on the right. Cards move via buttons or drag-and-drop.
struct ManifestBoard: View {
    var env: AppEnvironment
    private var manifest: ManifestModel { env.manifest }
    @State private var leftTargeted = false
    @State private var rightTargeted = false
    @State private var regionFor: Schemas.SupplySummary?

    var body: some View {
        VStack(spacing: 0) {
            if let category = manifest.categories.first(where: { $0.id == manifest.category }),
               let description = category.description {
                HStack {
                    Text(description).font(.callout).foregroundStyle(.secondary)
                    Spacer()
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 8)
                Divider()
            }
            HStack(spacing: 0) {
                column(
                    title: "Available",
                    subtitle: "Move right to stow on Snug Harbor",
                    items: manifest.leftSupplies,
                    onRight: false,
                    targeted: leftTargeted,
                    highlight: .orange
                )
                .dropDestination(for: String.self) { ids, _ in
                    var handled = false
                    for id in ids {
                        if let item = manifest.supply(id: id), manifest.isOnRight(item) {
                            manifest.moveLeft(item)
                            handled = true
                        }
                    }
                    return handled
                } isTargeted: { leftTargeted = $0 }

                Divider()

                column(
                    title: "On Snug Harbor",
                    subtitle: "Move left to remove from Snug Harbor",
                    items: manifest.rightSupplies,
                    onRight: true,
                    targeted: rightTargeted,
                    highlight: .accentColor
                )
                .dropDestination(for: String.self) { ids, _ in
                    var handled = false
                    for id in ids {
                        guard let item = manifest.supply(id: id), !manifest.isOnRight(item) else { continue }
                        if manifest.isMarkedForRemoval(item.id) {
                            manifest.moveRight(item)
                            handled = true
                        } else if item.status.available {
                            if manifest.needsRegion(item) {
                                regionFor = item
                            } else {
                                manifest.moveRight(item)
                            }
                            handled = true
                        }
                    }
                    return handled
                } isTargeted: { rightTargeted = $0 }
            }
        }
        .overlay {
            if manifest.filteredSupplies.isEmpty && !manifest.isLoading {
                ContentUnavailableView.search(text: manifest.search)
            }
        }
        .sheet(item: $regionFor) { item in
            VStack(alignment: .leading) {
                Text("\(item.title) needs a region").font(.headline)
                RegionPicker(manifest: manifest) { region in
                    regionFor = nil
                    manifest.moveRight(item, region: region)
                }
                HStack {
                    Spacer()
                    Button("Cancel") { regionFor = nil }
                }
            }
            .padding()
        }
    }

    private func column(
        title: String,
        subtitle: String,
        items: [Schemas.SupplySummary],
        onRight: Bool,
        targeted: Bool,
        highlight: Color
    ) -> some View {
        VStack(spacing: 0) {
            HStack(alignment: .firstTextBaseline) {
                Text(title).font(.headline)
                Text("\(items.count)")
                    .font(.caption.monospacedDigit())
                    .padding(.horizontal, 7)
                    .padding(.vertical, 2)
                    .background(.secondary.opacity(0.15), in: Capsule())
                Spacer()
                Text(subtitle).font(.caption).foregroundStyle(.secondary)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)
            .background(.bar)
            Divider()
            ScrollView {
                if items.isEmpty {
                    VStack(spacing: 6) {
                        Image(systemName: onRight ? "arrow.right.square" : "checkmark.circle")
                            .font(.title2)
                            .foregroundStyle(.tertiary)
                        Text(onRight ? "Drag or move cards here to stow them" : "Everything in this view is on Snug Harbor")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, 48)
                } else {
                    LazyVStack(spacing: 10) {
                        ForEach(items) { item in
                            SupplyCard(env: env, item: item, onRight: onRight)
                        }
                    }
                    .padding(12)
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(targeted ? highlight.opacity(0.08) : Color.clear)
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .stroke(targeted ? highlight : .clear, style: StrokeStyle(lineWidth: 2, dash: [6, 4]))
                .padding(4)
        )
    }
}

struct SupplyCard: View {
    var env: AppEnvironment
    var item: Schemas.SupplySummary
    var onRight: Bool
    @State private var variant: String?
    @State private var choosingRegion = false

    private var manifest: ManifestModel { env.manifest }
    private var chosenVariant: String { variant ?? manifest.picks.first { $0.supplyId == item.id }?.variant ?? item.defaultVariant }
    private var isPendingAdd: Bool { manifest.isPicked(item.id) }
    private var isPendingRemove: Bool { manifest.isMarkedForRemoval(item.id) }
    private var canDrag: Bool { onRight || isPendingRemove || item.status.available }

    var body: some View {
        cardBody
            .modifier(DraggableIf(enabled: canDrag, payload: item.id))
            .popover(isPresented: $choosingRegion) {
                RegionPicker(manifest: manifest) { region in
                    choosingRegion = false
                    manifest.moveRight(item, variant: chosenVariant, region: region)
                }
            }
    }

    private var cardBody: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: Format.categorySymbol(item.category))
                    .font(.title3)
                    .frame(width: 24)
                    .foregroundStyle(categoryColor(item.category))
                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 6) {
                        Text(item.title).font(.headline)
                        statusBadge
                    }
                    Text(item.summary)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .lineLimit(3)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: 4)
            }

            HStack(spacing: 10) {
                if let publisher = item.publisher { Text(publisher) }
                Text(item.licence.name)
                if let fit = modelFit { Text("Needs \(Format.bytes(fit.ramBytes)) RAM · \(fitText(fit.fit))") }
                Spacer(minLength: 0)
            }
            .font(.caption)
            .foregroundStyle(.tertiary)

            HStack(spacing: 8) {
                if onRight {
                    if isPendingAdd {
                        variantPicker
                    } else {
                        Text(Format.bytes(manifest.stowedBytes(item)))
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button {
                        manifest.moveLeft(item)
                    } label: {
                        Label(isPendingAdd ? "Undo" : "Remove", systemImage: "arrow.left")
                    }
                    .controlSize(.small)
                    .tint(isPendingAdd ? .secondary : .red)
                } else {
                    if isPendingRemove {
                        Text("Frees ~\(Format.bytes(manifest.stowedBytes(item)))")
                            .font(.caption)
                            .foregroundStyle(.orange)
                        Spacer()
                        Button {
                            manifest.moveRight(item)
                        } label: {
                            Label("Keep", systemImage: "arrow.right")
                        }
                        .controlSize(.small)
                    } else if item.status.available {
                        variantPicker
                        Spacer()
                        Button {
                            moveToRight()
                        } label: {
                            Label("Stow", systemImage: "arrow.right")
                        }
                        .controlSize(.small)
                    } else if let reason = item.status.unavailableReason {
                        Text(unavailableText(reason))
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        Spacer()
                    }
                }
            }
        }
        .padding(12)
        .background(cardBackground, in: RoundedRectangle(cornerRadius: 10))
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .stroke(cardBorder, lineWidth: isPendingAdd || isPendingRemove ? 1.5 : 1)
        )
    }

    @ViewBuilder
    private var statusBadge: some View {
        if isPendingAdd {
            FitBadge(label: "Will add", color: .blue)
        } else if isPendingRemove {
            FitBadge(label: "Will remove", color: .orange)
        } else if manifest.isStowed(item) {
            FitBadge(label: "Stowed", color: .green)
        } else if let reason = item.status.unavailableReason {
            FitBadge(label: unavailableText(reason), color: .secondary)
        }
    }

    private var variantPicker: some View {
        Picker("Variant", selection: Binding(get: { chosenVariant }, set: { choose($0) })) {
            ForEach(item.variants) { v in
                Text("\(v.title) · \(Format.bytes(v.approxBytes))").tag(v.id)
            }
        }
        .labelsHidden()
        .controlSize(.small)
        .fixedSize()
    }

    private var cardBackground: Color {
        if isPendingAdd { return Color.accentColor.opacity(0.08) }
        if isPendingRemove { return Color.orange.opacity(0.08) }
        return Color.secondary.opacity(0.06)
    }

    private var cardBorder: Color {
        if isPendingAdd { return Color.accentColor.opacity(0.6) }
        if isPendingRemove { return Color.orange.opacity(0.6) }
        return Color.secondary.opacity(0.15)
    }

    private var modelFit: Schemas.SupplyStatus.ModelFitPayloadPayload? {
        item.status.modelFit?.first { $0.variant == chosenVariant }
    }

    private func choose(_ id: String) {
        variant = id
        if let pick = manifest.picks.first(where: { $0.supplyId == item.id }) {
            manifest.pick(item, variant: id, region: pick.region)
        }
    }

    private func moveToRight() {
        if manifest.needsRegion(item) {
            choosingRegion = true
        } else {
            manifest.moveRight(item, variant: chosenVariant)
        }
    }

    private func unavailableText(_ reason: Schemas.SupplyStatus.UnavailableReasonPayload) -> String {
        switch reason {
        case .laterPhase: "Coming later"
        case .retired: "Retired"
        case .credentialsRequired: "Needs an account"
        }
    }

    private func fitText(_ fit: Schemas.ModelFit) -> String {
        switch fit {
        case .fits: "fits this Mac"
        case .tight: "tight on this Mac"
        case .tooLarge: "too large for this Mac"
        }
    }
}

private struct DraggableIf: ViewModifier {
    var enabled: Bool
    var payload: String

    @ViewBuilder
    func body(content: Content) -> some View {
        if enabled {
            content.draggable(payload)
        } else {
            content
        }
    }
}

struct LoadoutsList: View {
    var env: AppEnvironment
    @State private var regionFor: Schemas.Loadout?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                Text("Loadouts").font(.title2.bold())
                Text("A loadout is a ready-made set of items sized for a drive. Review its stow plan before anything downloads.")
                    .foregroundStyle(.secondary)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 260), spacing: 12)], spacing: 12) {
                    ForEach(env.manifest.loadouts) { loadout in
                        LoadoutCard(loadout: loadout, recommended: false) {
                            if ManifestModel.loadoutNeedsRegion(loadout) {
                                regionFor = loadout
                            } else {
                                env.review(ManifestModel.loadoutRequest(loadout, region: nil, dockId: env.manifest.targetDockId))
                            }
                        }
                    }
                }
            }
            .padding(20)
        }
        .sheet(item: $regionFor) { loadout in
            VStack(alignment: .leading) {
                Text("\(loadout.title) needs a region for maps").font(.headline)
                RegionPicker(manifest: env.manifest) { region in
                    regionFor = nil
                    env.review(ManifestModel.loadoutRequest(loadout, region: region, dockId: env.manifest.targetDockId))
                }
                HStack {
                    Spacer()
                    Button("Cancel") { regionFor = nil }
                }
            }
            .padding()
        }
    }
}

struct LoadoutCard: View {
    var loadout: Schemas.Loadout
    var recommended: Bool
    var selected = false
    var action: () -> Void
    var actionTitle = "Review stow plan…"

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(loadout.title).font(.headline)
                Spacer()
                if recommended { FitBadge(label: "Recommended", color: .blue) }
            }
            Text(loadout.summary).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            HStack {
                Label("\(loadout.items.count) items", systemImage: "square.stack")
                Label("About \(Format.bytes(loadout.approxBytes))", systemImage: "arrow.down.circle")
            }
            .font(.caption).foregroundStyle(.secondary)
            Text("Sized for drives of \(Format.bytes(loadout.driveBytes)) or more").font(.caption).foregroundStyle(.tertiary)
            Spacer(minLength: 0)
            HStack {
                Spacer()
                Button(actionTitle, action: action)
            }
        }
        .padding(12)
        .frame(maxHeight: .infinity, alignment: .top)
        .background(selected ? Color.accentColor.opacity(0.12) : Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(selected ? Color.accentColor : .clear, lineWidth: 2))
    }
}

/// Searches the gazetteer for a map region.
struct RegionPicker: View {
    var manifest: ManifestModel
    var onPick: (Schemas.Region) -> Void
    @State private var query = ""
    @State private var results: [Schemas.RegionEntry] = []

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            TextField("Country, state or city", text: $query)
                .textFieldStyle(.roundedBorder)
            List(results) { entry in
                Button {
                    onPick(ManifestModel.region(entry))
                } label: {
                    VStack(alignment: .leading) {
                        HStack(spacing: 6) {
                            Text(entry.name)
                            if let local = entry.localName, local != entry.name {
                                Text(local).foregroundStyle(.secondary)
                            }
                        }
                        Text([entry.parentName, entry.country].compactMap { $0 }.joined(separator: ", "))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                .buttonStyle(.plain)
            }
            .frame(minHeight: 200)
        }
        .frame(width: 320)
        .padding()
        .task(id: query) {
            try? await Task.sleep(for: .milliseconds(250))
            results = await manifest.searchRegions(query)
        }
    }
}
