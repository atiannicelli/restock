import HarborAPI
import HarborKit
import SwiftUI

private enum ManifestSection: Hashable {
    case all
    case loadouts
    case category(Schemas.CatalogCategory)
}

/// Browse the manifest as full-width slider cards: slide a card right to stow it on Snug Harbor, or left to remove it.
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
                    ManifestSliderList(env: env)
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

/// Full-width list of slider cards: each row is a horizontal track with Not stowed on the left and On Snug Harbor on the right.
struct ManifestSliderList: View {
    var env: AppEnvironment
    private var manifest: ManifestModel { env.manifest }

    var body: some View {
        VStack(spacing: 0) {
            headerBar
            Divider()
            ScrollView {
                LazyVStack(spacing: 10) {
                    if let category = manifest.categories.first(where: { $0.id == manifest.category }),
                       let description = category.description {
                        HStack {
                            Text(description).font(.callout).foregroundStyle(.secondary)
                            Spacer()
                        }
                        .padding(.bottom, 4)
                    }
                    ForEach(manifest.filteredSupplies) { item in
                        SupplySliderRow(env: env, item: item)
                    }
                }
                .padding(16)
            }
        }
        .overlay {
            if manifest.filteredSupplies.isEmpty && !manifest.isLoading {
                ContentUnavailableView.search(text: manifest.search)
            }
        }
    }

    private var headerBar: some View {
        HStack {
            HStack(spacing: 6) {
                Image(systemName: "arrow.left")
                    .font(.caption.bold())
                    .foregroundStyle(.secondary)
                Text("Not stowed").font(.headline)
                countPill(manifest.leftSupplies.count)
            }
            Spacer()
            Text("Slide any card right to stow, or left to remove")
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer()
            HStack(spacing: 6) {
                countPill(manifest.rightSupplies.count)
                Text("On Snug Harbor").font(.headline)
                Image(systemName: "arrow.right")
                    .font(.caption.bold())
                    .foregroundStyle(.green)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .background(.bar)
    }

    private func countPill(_ count: Int) -> some View {
        Text("\(count)")
            .font(.caption.monospacedDigit())
            .padding(.horizontal, 7)
            .padding(.vertical, 2)
            .background(.secondary.opacity(0.15), in: Capsule())
    }
}

/// One full-width slider track containing a single supply card that slides between Left (Not stowed) and Right (On Snug Harbor).
struct SupplySliderRow: View {
    var env: AppEnvironment
    var item: Schemas.SupplySummary
    @State private var variant: String?
    @State private var choosingRegion = false
    @State private var trackWidth: CGFloat = 700
    @State private var dragDelta: CGFloat = 0
    @State private var isDragging = false

    private var manifest: ManifestModel { env.manifest }
    private var onRight: Bool { manifest.isOnRight(item) }
    private var isPendingAdd: Bool { manifest.isPicked(item.id) }
    private var isPendingRemove: Bool { manifest.isMarkedForRemoval(item.id) }
    private var canSlide: Bool { onRight || isPendingRemove || item.status.available }
    private var chosenVariant: String { variant ?? manifest.picks.first { $0.supplyId == item.id }?.variant ?? item.defaultVariant }

    private let trackInset: CGFloat = 5
    private var cardWidth: CGFloat {
        let available = max(trackWidth - trackInset * 2, 280)
        return min(max(available * 0.62, 320), available)
    }
    private var maxOffset: CGFloat {
        max(0, trackWidth - cardWidth - trackInset * 2)
    }
    private var baseOffset: CGFloat {
        onRight ? maxOffset : 0
    }
    private var currentOffset: CGFloat {
        min(maxOffset, max(0, baseOffset + dragDelta))
    }
    private var slideProgress: CGFloat {
        maxOffset > 0 ? currentOffset / maxOffset : (onRight ? 1 : 0)
    }

    var body: some View {
        ZStack(alignment: .leading) {
            trackBackground
            cardView
                .frame(width: cardWidth, alignment: .leading)
                .offset(x: trackInset + currentOffset)
                .gesture(slideGesture)
        }
        .padding(.vertical, trackInset)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(trackFill, in: RoundedRectangle(cornerRadius: 13))
        .overlay(
            RoundedRectangle(cornerRadius: 13)
                .stroke(trackBorder, lineWidth: 1)
        )
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { trackWidth = $0 }
        .animation(.spring(response: 0.28, dampingFraction: 0.84), value: onRight)
        .animation(.spring(response: 0.25, dampingFraction: 0.86), value: isDragging)
        .popover(isPresented: $choosingRegion) {
            RegionPicker(manifest: manifest) { region in
                choosingRegion = false
                manifest.moveRight(item, variant: chosenVariant, region: region)
            }
        }
    }

    /// Clickable guide labels on whichever half of the track is uncovered.
    private var trackBackground: some View {
        HStack(spacing: 0) {
            Button {
                if onRight {
                    withAnimation(.spring(response: 0.28, dampingFraction: 0.84)) {
                        manifest.moveLeft(item)
                    }
                }
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: "arrow.left")
                    Text(isPendingAdd ? "Undo add" : "Slide left to remove")
                }
                .font(.callout.weight(.medium))
                .foregroundStyle(isPendingAdd ? Color.secondary : Color.orange)
                .padding(.horizontal, 18)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .opacity(Double(slideProgress) * 0.9)
            .disabled(!onRight)

            Button {
                if !onRight && canSlide {
                    triggerMoveRight()
                }
            } label: {
                HStack(spacing: 6) {
                    Text(isPendingRemove ? "Keep on Snug Harbor" : "Slide right to stow")
                    Image(systemName: "arrow.right")
                }
                .font(.callout.weight(.medium))
                .foregroundStyle(Color.accentColor)
                .padding(.horizontal, 18)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .trailing)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .opacity(canSlide ? Double(1 - slideProgress) * 0.9 : 0)
            .disabled(onRight || !canSlide)
        }
    }

    private var slideGesture: some Gesture {
        DragGesture(minimumDistance: 8)
            .onChanged { value in
                guard canSlide else { return }
                isDragging = true
                dragDelta = value.translation.width
            }
            .onEnded { value in
                guard canSlide else { return }
                let projected = baseOffset + value.predictedEndTranslation.width * 0.45
                let threshold = onRight ? maxOffset * 0.55 : maxOffset * 0.45
                let shouldBeRight = projected >= threshold
                withAnimation(.spring(response: 0.28, dampingFraction: 0.84)) {
                    dragDelta = 0
                    isDragging = false
                    if shouldBeRight && !onRight {
                        triggerMoveRight()
                    } else if !shouldBeRight && onRight {
                        manifest.moveLeft(item)
                    }
                }
            }
    }

    private var cardView: some View {
        HStack(spacing: 12) {
            if canSlide {
                Image(systemName: "line.3.horizontal")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .help("Drag left or right")
            }

            Image(systemName: Format.categorySymbol(item.category))
                .font(.title2)
                .frame(width: 26)
                .foregroundStyle(categoryColor(item.category))

            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 6) {
                    Text(item.title).font(.headline)
                    statusBadge
                }
                Text(item.summary)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 10) {
                    if let publisher = item.publisher { Text(publisher) }
                    Text(item.licence.name)
                    if let fit = modelFit { Text("Needs \(Format.bytes(fit.ramBytes)) RAM · \(fitText(fit.fit))") }
                }
                .font(.caption)
                .foregroundStyle(.tertiary)
            }

            Spacer(minLength: 8)

            VStack(alignment: .trailing, spacing: 6) {
                if !manifest.isStowed(item) && item.status.available {
                    Picker("Variant", selection: Binding(get: { chosenVariant }, set: { choose($0) })) {
                        ForEach(item.variants) { v in
                            Text("\(v.title) · \(Format.bytes(v.approxBytes))").tag(v.id)
                        }
                    }
                    .labelsHidden()
                    .controlSize(.small)
                    .fixedSize()
                } else if manifest.isStowed(item) {
                    Text(isPendingRemove ? "Frees ~\(Format.bytes(manifest.stowedBytes(item)))" : Format.bytes(manifest.stowedBytes(item)))
                        .font(.caption)
                        .foregroundStyle(isPendingRemove ? Color.orange : Color.secondary)
                }

                if canSlide {
                    Button {
                        if onRight {
                            withAnimation(.spring(response: 0.28, dampingFraction: 0.84)) {
                                manifest.moveLeft(item)
                            }
                        } else {
                            triggerMoveRight()
                        }
                    } label: {
                        if onRight {
                            Label(isPendingAdd ? "Undo" : "Remove", systemImage: "arrow.left")
                        } else {
                            Label(isPendingRemove ? "Keep" : "Stow", systemImage: "arrow.right")
                        }
                    }
                    .controlSize(.small)
                    .tint(onRight ? (isPendingAdd ? .secondary : .orange) : .accentColor)
                }
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .background(.background, in: RoundedRectangle(cornerRadius: 10))
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .stroke(cardBorder, lineWidth: isDragging || isPendingAdd || isPendingRemove ? 1.5 : 1)
        )
        .shadow(color: .black.opacity(isDragging ? 0.16 : 0.06), radius: isDragging ? 8 : 2, y: isDragging ? 3 : 1)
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

    private var trackFill: Color {
        if isPendingAdd { return Color.accentColor.opacity(0.10) }
        if isPendingRemove { return Color.orange.opacity(0.10) }
        if onRight { return Color.green.opacity(0.08) }
        return Color.secondary.opacity(0.06)
    }

    private var trackBorder: Color {
        if isPendingAdd { return Color.accentColor.opacity(0.35) }
        if isPendingRemove { return Color.orange.opacity(0.35) }
        if onRight { return Color.green.opacity(0.25) }
        return Color.secondary.opacity(0.15)
    }

    private var cardBorder: Color {
        if isPendingAdd { return Color.accentColor.opacity(0.75) }
        if isPendingRemove { return Color.orange.opacity(0.75) }
        if onRight { return Color.green.opacity(0.45) }
        return Color.secondary.opacity(0.22)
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

    private func triggerMoveRight() {
        if !manifest.isStowed(item) && manifest.needsRegion(item) {
            choosingRegion = true
        } else {
            withAnimation(.spring(response: 0.28, dampingFraction: 0.84)) {
                manifest.moveRight(item, variant: chosenVariant)
            }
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
