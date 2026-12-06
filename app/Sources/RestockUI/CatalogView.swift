import RestockAPI
import RestockKit
import SwiftUI

/// Browse the catalog by category, choose variants, and review the storage plan for the picks or a starter kit.
struct CatalogView: View {
    @Bindable var env: AppEnvironment
    private var catalog: CatalogModel { env.catalog }

    var body: some View {
        @Bindable var catalog = env.catalog
        HStack(spacing: 0) {
            List(selection: $catalog.category) {
                Label("Starter kits", systemImage: "shippingbox.and.arrow.backward")
                    .tag(Schemas.CatalogCategory?.none)
                Section("Categories") {
                    ForEach(catalog.categories) { category in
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
                if catalog.category == nil && catalog.search.isEmpty {
                    KitsList(env: env)
                } else {
                    itemsList
                }
                if !catalog.picks.isEmpty {
                    Divider()
                    picksBar
                }
            }
        }
        .searchable(text: $catalog.search, prompt: "Search the catalog")
        .toolbar {
            Toggle("Show unavailable", isOn: $catalog.showUnavailable)
        }
        .task(id: env.store.catalogRevision) { await catalog.load() }
        .overlay {
            if let error = catalog.loadError, catalog.items.isEmpty {
                ContentUnavailableView("Catalog unavailable", systemImage: "books.vertical", description: Text(error))
            }
        }
    }

    private var itemsList: some View {
        List {
            if let category = catalog.categories.first(where: { $0.id == catalog.category }), let description = category.description {
                Text(description).foregroundStyle(.secondary)
            }
            ForEach(catalog.filteredItems) { item in
                CatalogItemRow(env: env, item: item)
            }
        }
        .overlay {
            if catalog.filteredItems.isEmpty && !catalog.isLoading {
                ContentUnavailableView.search(text: catalog.search)
            }
        }
    }

    private var picksBar: some View {
        @Bindable var catalog = env.catalog
        return HStack(spacing: 12) {
            Image(systemName: "cart")
            VStack(alignment: .leading) {
                Text(catalog.picks.count == 1 ? "1 item picked" : "\(catalog.picks.count) items picked").bold()
                Text(catalog.picks.map(\.title).joined(separator: ", ")).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Text("About \(Format.bytes(catalog.approxPickedBytes))").foregroundStyle(.secondary)
            Picker("Drive", selection: $catalog.targetVolumeId) {
                Text("Best fit").tag(String?.none)
                ForEach(env.store.volumes.filter(\.adopted)) { volume in
                    Text(volume.name).tag(Optional(volume.id))
                }
            }
            .fixedSize()
            Button("Clear") { catalog.clearPicks() }
            Button("Review storage plan…") { env.review(catalog.planRequest()) }
                .buttonStyle(.borderedProminent)
        }
        .padding(12)
        .background(.bar)
    }
}

struct CatalogItemRow: View {
    var env: AppEnvironment
    var item: Schemas.CatalogItemSummary
    @State private var variant: String?
    @State private var choosingRegion = false

    private var catalog: CatalogModel { env.catalog }
    private var chosenVariant: String { variant ?? catalog.picks.first { $0.itemId == item.id }?.variant ?? item.defaultVariant }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            Image(systemName: Format.categorySymbol(item.category))
                .font(.title2).frame(width: 28).foregroundStyle(categoryColor(item.category))
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 6) {
                    Text(item.title).font(.headline)
                    if catalog.isStocked(item) { FitBadge(label: "Stocked", color: .green) }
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
                    if catalog.isPicked(item.id) {
                        Button("Remove", systemImage: "checkmark.circle.fill") { catalog.unpick(item.id) }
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
            RegionPicker(catalog: catalog) { region in
                choosingRegion = false
                catalog.pick(item, variant: chosenVariant, region: region)
            }
        }
    }

    private var modelFit: Schemas.CatalogItemStatus.ModelFitPayloadPayload? {
        item.status.modelFit?.first { $0.variant == chosenVariant }
    }

    private func choose(_ id: String) {
        variant = id
        if let pick = catalog.picks.first(where: { $0.itemId == item.id }) {
            catalog.pick(item, variant: id, region: pick.region)
        }
    }

    private func add() {
        if catalog.needsRegion(item) {
            choosingRegion = true
        } else {
            catalog.pick(item, variant: chosenVariant)
        }
    }

    private func unavailableText(_ reason: Schemas.CatalogItemStatus.UnavailableReasonPayload) -> String {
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

struct KitsList: View {
    var env: AppEnvironment
    @State private var regionFor: Schemas.Kit?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                Text("Starter kits").font(.title2.bold())
                Text("A starter kit is a ready-made set of items sized for a drive. Review its storage plan before anything downloads.")
                    .foregroundStyle(.secondary)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 260), spacing: 12)], spacing: 12) {
                    ForEach(env.catalog.kits) { kit in
                        KitCard(kit: kit, recommended: false) {
                            if CatalogModel.kitNeedsRegion(kit) {
                                regionFor = kit
                            } else {
                                env.review(CatalogModel.kitRequest(kit, region: nil, volumeId: env.catalog.targetVolumeId))
                            }
                        }
                    }
                }
            }
            .padding(20)
        }
        .sheet(item: $regionFor) { kit in
            VStack(alignment: .leading) {
                Text("\(kit.title) needs a region for maps").font(.headline)
                RegionPicker(catalog: env.catalog) { region in
                    regionFor = nil
                    env.review(CatalogModel.kitRequest(kit, region: region, volumeId: env.catalog.targetVolumeId))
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

struct KitCard: View {
    var kit: Schemas.Kit
    var recommended: Bool
    var selected = false
    var action: () -> Void
    var actionTitle = "Review plan…"

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(kit.title).font(.headline)
                Spacer()
                if recommended { FitBadge(label: "Recommended", color: .blue) }
            }
            Text(kit.summary).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            HStack {
                Label("\(kit.items.count) items", systemImage: "square.stack")
                Label("About \(Format.bytes(kit.approxBytes))", systemImage: "arrow.down.circle")
            }
            .font(.caption).foregroundStyle(.secondary)
            Text("Sized for drives of \(Format.bytes(kit.driveBytes)) or more").font(.caption).foregroundStyle(.tertiary)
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
    var catalog: CatalogModel
    var onPick: (Schemas.Region) -> Void
    @State private var query = ""
    @State private var results: [Schemas.RegionEntry] = []

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            TextField("Country, state or city", text: $query)
                .textFieldStyle(.roundedBorder)
            List(results) { entry in
                Button {
                    onPick(CatalogModel.region(entry))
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
            results = await catalog.searchRegions(query)
        }
    }
}
