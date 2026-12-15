import HarborAPI
import HarborKit
import SwiftUI

/// Browse the manifest by category, choose variants, and review the stow plan for the picks or a loadout.
struct ManifestView: View {
    @Bindable var env: AppEnvironment
    private var manifest: ManifestModel { env.manifest }

    var body: some View {
        @Bindable var manifest = env.manifest
        HStack(spacing: 0) {
            List(selection: $manifest.category) {
                Label("Loadouts", systemImage: "shippingbox.and.arrow.backward")
                    .tag(Schemas.CatalogCategory?.none)
                Section("Categories") {
                    ForEach(manifest.categories) { category in
                        Label(category.title, systemImage: Format.categorySymbol(category.id))
                            .badge(category.itemCount)
                            .tag(Optional(category.id))
                    }
                }
            }
            .listStyle(.sidebar)
            .frame(width: 210)
            Divider()
            VStack(spacing: 0) {
                if manifest.category == nil && manifest.search.isEmpty {
                    LoadoutsList(env: env)
                } else {
                    itemsList
                }
                if !manifest.picks.isEmpty {
                    Divider()
                    picksBar
                }
            }
        }
        .searchable(text: $manifest.search, prompt: "Search the manifest")
        .toolbar {
            Toggle("Show unavailable", isOn: $manifest.showUnavailable)
        }
        .task(id: env.store.manifestRevision) { await manifest.load() }
        .overlay {
            if let error = manifest.loadError, manifest.supplies.isEmpty {
                ContentUnavailableView("Manifest unavailable", systemImage: "books.vertical", description: Text(error))
            }
        }
    }

    private var itemsList: some View {
        List {
            if let category = manifest.categories.first(where: { $0.id == manifest.category }), let description = category.description {
                Text(description).foregroundStyle(.secondary)
            }
            ForEach(manifest.filteredSupplies) { item in
                SupplyRow(env: env, item: item)
            }
        }
        .overlay {
            if manifest.filteredSupplies.isEmpty && !manifest.isLoading {
                ContentUnavailableView.search(text: manifest.search)
            }
        }
    }

    private var picksBar: some View {
        @Bindable var manifest = env.manifest
        return HStack(spacing: 12) {
            Image(systemName: "cart")
            VStack(alignment: .leading) {
                Text(manifest.picks.count == 1 ? "1 item picked" : "\(manifest.picks.count) items picked").bold()
                Text(manifest.picks.map(\.title).joined(separator: ", ")).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Text("About \(Format.bytes(manifest.approxPickedBytes))").foregroundStyle(.secondary)
            Picker("Drive", selection: $manifest.targetDockId) {
                Text("Best fit").tag(String?.none)
                ForEach(env.store.docks.filter(\.adopted)) { dock in
                    Text(dock.name).tag(Optional(dock.id))
                }
            }
            .fixedSize()
            Button("Clear") { manifest.clearPicks() }
            Button("Review stow plan…") { env.review(manifest.stowPlanRequest()) }
                .buttonStyle(.borderedProminent)
        }
        .padding(12)
        .background(.bar)
    }
}

struct SupplyRow: View {
    var env: AppEnvironment
    var item: Schemas.SupplySummary
    @State private var variant: String?
    @State private var choosingRegion = false

    private var manifest: ManifestModel { env.manifest }
    private var chosenVariant: String { variant ?? manifest.picks.first { $0.supplyId == item.id }?.variant ?? item.defaultVariant }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            Image(systemName: Format.categorySymbol(item.category))
                .font(.title2).frame(width: 28).foregroundStyle(categoryColor(item.category))
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 6) {
                    Text(item.title).font(.headline)
                    if manifest.isStowed(item) { FitBadge(label: "Stowed", color: .green) }
                    if item.licence.review { FitBadge(label: "Licence review", color: .orange) }
                    if let reason = item.status.unavailableReason { FitBadge(label: unavailableText(reason), color: .secondary) }
                }
                Text(item.summary).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 10) {
                    if let publisher = item.publisher { Text(publisher) }
                    Text(item.licence.name)
                    if let fit = modelFit { Text("Needs \(Format.bytes(fit.ramBytes)) memory · \(fitText(fit.fit))") }
                }
                .font(.caption).foregroundStyle(.tertiary)
            }
            Spacer()
            if item.status.available {
                VStack(alignment: .trailing, spacing: 6) {
                    Picker("Variant", selection: Binding(get: { chosenVariant }, set: { choose($0) })) {
                        ForEach(item.variants) { variant in
                            Text("\(variant.title) · \(Format.bytes(variant.approxBytes))").tag(variant.id)
                        }
                    }
                    .labelsHidden()
                    .fixedSize()
                    if manifest.isPicked(item.id) {
                        Button("Remove", systemImage: "checkmark.circle.fill") { manifest.unpick(item.id) }
                            .tint(.green)
                    } else {
                        Button("Add", systemImage: "plus.circle") { add() }
                    }
                }
                .controlSize(.small)
            }
        }
        .padding(.vertical, 4)
        .popover(isPresented: $choosingRegion) {
            RegionPicker(manifest: manifest) { region in
                choosingRegion = false
                manifest.pick(item, variant: chosenVariant, region: region)
            }
        }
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

    private func add() {
        if manifest.needsRegion(item) {
            choosingRegion = true
        } else {
            manifest.pick(item, variant: chosenVariant)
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
