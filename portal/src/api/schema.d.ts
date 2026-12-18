// Generated from api/portal.openapi.yaml by scripts/gen-api.mjs. Do not edit; run `npm run gen:api`.

export type paths = {
    "/status": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Server status for the Home page
         * @description Whether the internet is up, whether sharing is on, the addresses to show and encode as a QR code, and a
         *     summary of what is stowed and how fresh it is. The portal draws the QR code itself.
         */
        get: operations["getStatus"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/sections": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** The portal's sections and whether each has content */
        get: operations["listSections"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/library/books": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List stowed books
         * @description Every ZIM file that is stowed and served, from every dock that is online.
         */
        get: operations["listBooks"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/library/books/{book_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                book_id: components["parameters"]["BookId"];
            };
            cookie?: never;
        };
        /** Get one book */
        get: operations["getBook"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/library/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Full-text search across books
         * @description Proxies kiwix-serve's `/search` and returns JSON. kiwix-serve can search several books at once only when they
         *     share a language, so a search covers one language. With `books` it searches those books, which must share a
         *     language. Without `books` it searches every book with a full-text index in `lang`. When `lang` is omitted it
         *     uses the first language in `Accept-Language` that has stowed books, then English, then the language with
         *     the most books.
         */
        get: operations["searchLibrary"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/library/suggest": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Title suggestions while typing
         * @description Matches page titles with kiwix-serve's `/suggest`. With `book` it suggests from that book; without it, it asks
         *     every book in `lang` and merges the results. A book with a full-text index adds a `full_text` suggestion
         *     that links to a search.
         */
        get: operations["suggestLibrary"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Search everything at once
         * @description Runs the query against each group in parallel and returns the top results of each. Library search follows the
         *     language rules of `GET /library/search`. Places and addresses are ranked by relevance and, with `lat` and
         *     `lon`, by distance. Documents are matched by keyword against library documents only (session documents stay
         *     inside their chat). A group whose section is unavailable comes back with `available: false` and no results
         *     rather than failing the request.
         */
        get: operations["search"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/maps": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Stowed maps, styles and the initial view */
        get: operations["getMaps"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/maps/styles/{style_id}.json": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                style_id: string;
            };
            cookie?: never;
        };
        /**
         * Get a generated MapLibre style
         * @description A [MapLibre style](https://maplibre.org/maplibre-style-spec/) for every stowed map: the world overview at low
         *     zooms and each region at higher zooms, one source per theme file. Sources use `pmtiles://` URLs to
         *     `/maps/data/...`. When the map fonts and icons (`runtime-map-assets`) are stowed, `glyphs` and `sprite`
         *     point at `/maps/assets/...`; otherwise the style omits them and the portal fills in (see
         *     `MapStyleDocument`). URLs are absolute, built from the request's `Host`. The style references nothing
         *     outside the Mac. It changes whenever a map is stowed, resupplied or removed; use the `ETag`.
         */
        get: operations["getMapStyle"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/places/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Search places by name, category or emergency group
         * @description Needs at least one of `q`, `category` and `group`. Text matches are ranked by FTS5 relevance and, with `lat`
         *     and `lon`, by distance too. When several regions are stowed, every index that overlaps the search area is
         *     queried and the results are merged by GERS id.
         */
        get: operations["searchPlaces"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/places/nearest": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Find the nearest places in an emergency group
         * @description Uses the R*Tree with an expanding box and exact great-circle distance. Results are sorted by distance and carry
         *     `distance_m` and `bearing_deg`. A point outside every stowed region returns no results with
         *     `in_coverage: false`.
         */
        get: operations["nearestPlaces"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/places/categories": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Emergency groups and the categories present in the index */
        get: operations["listPlaceCategories"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/places/{place_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Overture GERS id. */
                place_id: components["schemas"]["GersId"];
            };
            cookie?: never;
        };
        /** Get a place's details */
        get: operations["getPlace"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/addresses/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Search addresses
         * @description Matches house number, street, unit, postcode and locality with FTS5, for example `12 Main St Springfield`.
         *     Needs the `places-addresses` variant of the search index; otherwise it returns `503 section_unavailable` with
         *     reason `no_address_index`.
         */
        get: operations["searchAddresses"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/reverse": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * What is at this point
         * @description The nearest address within `radius_m` (when addresses are stowed) and the divisions that contain the point,
         *     smallest first (for example locality, county, region, country), from point-in-polygon on the simplified areas.
         */
        get: operations["reverseGeocode"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/divisions/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Search towns, counties, regions and countries */
        get: operations["searchDivisions"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Whether Ask is available, its model, tools and upload rules */
        get: operations["getAsk"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** List this browser's Ask sessions */
        get: operations["listAskSessions"];
        put?: never;
        /**
         * Start an Ask session
         * @description Each client can start 20 sessions a minute. Over that, the response is `429 rate_limited`.
         */
        post: operations["createAskSession"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        /**
         * Get a session with its messages and documents
         * @description A session owned by another browser's `harbor_client` cookie returns `404 not_found`, the same as an unknown id.
         */
        get: operations["getAskSession"];
        put?: never;
        post?: never;
        /**
         * Delete a session and its documents
         * @description Stops any answer in progress first.
         */
        delete: operations["deleteAskSession"];
        options?: never;
        head?: never;
        /** Rename a session */
        patch: operations["updateAskSession"];
        trace?: never;
    };
    "/ask/sessions/{session_id}/messages": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Ask a question and stream the answer
         * @description Stores the user's message, queues the request and streams the answer as
         *     [server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html). Browsers read the stream
         *     with `fetch` and a stream reader, because `EventSource` can't send a `POST`.
         *
         *     Each event has an `event:` line naming its type, an `id:` line with a sequence number that starts at 1 for
         *     each answer, and a `data:` line with one JSON object from `AskEvent` (whose `type` repeats the event name). A
         *     comment line (`: ping`) is sent every 15 seconds to keep the connection open.
         *
         *     A typical stream is `queued` (only while waiting), `start`, then any number of `thinking`, `tool_call`,
         *     `tool_result`, `citation` and `token` events, and finally `done` or `error`. Tools run for up to
         *     `max_tool_rounds` rounds.
         *
         *     The answer keeps generating if the connection drops. Re-attach with
         *     `GET /ask/sessions/{session_id}/messages/{message_id}/events`, or fetch the session once it's finished.
         *     Errors found before the stream starts (validation, a busy session, a full queue) come back as ordinary
         *     problem responses instead of a stream.
         */
        post: operations["sendAskMessage"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}/messages/{message_id}/events": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                /** @description The assistant message's id, from the `start` event. */
                message_id: components["schemas"]["MessageId"];
            };
            cookie?: never;
        };
        /**
         * Re-attach to an answer's event stream
         * @description Replays the answer's events after `Last-Event-ID` (or from the start) and then follows it live. If the answer
         *     has already finished, the stream holds only its `done` or `error` event. `EventSource` works here because this
         *     is a `GET`.
         */
        get: operations["streamAskMessage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}/stop": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Stop the answer in progress
         * @description Stops generating, or removes the request from the queue. The partial answer is kept with state `stopped`, and
         *     an open stream ends with `done`. Does nothing when the session is idle.
         */
        post: operations["stopAskMessage"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}/documents": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        /** List the documents attached to a session */
        get: operations["listSessionDocuments"];
        put?: never;
        /**
         * Attach a document to a session
         * @description Only when the admin allows LAN uploads and an embedding model is stowed (`GET /ask` reports both). The text
         *     is extracted and embedded in the background; the document is `processing` until then, and
         *     `search_my_docs` in this session searches it once it is `ready`. Limits come from `GET /ask`: 25 MB per file
         *     and 5 files per session by default. harbord reads PDF, HTML, Markdown and plain text itself and converts
         *     DOCX and RTF to text with macOS `textutil`.
         */
        post: operations["uploadSessionDocument"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}/documents/{document_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        /** Get a session document */
        get: operations["getSessionDocument"];
        put?: never;
        post?: never;
        /** Remove a document from a session */
        delete: operations["deleteSessionDocument"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ask/sessions/{session_id}/documents/{document_id}/content": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        /** Download a session document's original file */
        get: operations["getSessionDocumentContent"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/documents": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List library documents
         * @description Documents the admin uploaded from the Mac that are `ready`. Everyone's Ask can search them.
         */
        get: operations["listDocuments"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/documents/{document_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        /** Get a library document */
        get: operations["getDocument"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/documents/{document_id}/content": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        /** Download a library document's original file */
        get: operations["getDocumentContent"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/files": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List stowed files
         * @description Files from items served by the `files` service (OpenStax textbooks in the MVP; datasets, firmware and
         *     installers in Phase 2), grouped by the store entry they came from.
         */
        get: operations["listFiles"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/sources": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Publisher, licence, attribution and version of every stowed item
         * @description Every store entry that is serving or whose dock is offline, including runtimes such as kiwix-serve and
         *     Ollama, so the Sources page can credit everything Snug Harbor serves.
         */
        get: operations["listSources"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/learn": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Kolibri channels */
        get: operations["listLearnChannels"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/media": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Movies, TV, music and audiobooks served by Jellyfin
         * @description Jellyfin itself is served by the gateway under `/media/` (its web app at `/media/web/`) and has its own
         *     accounts. This lists its libraries and the address the Jellyfin apps connect to.
         */
        get: operations["listMediaLibraries"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/photos": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Where to reach the Immich photo server
         * @description Immich can't run under a path, so the gateway serves it on its own port. People sign in with the account the
         *     admin made for them in Snug Harbor and back up their phones from the Immich app. Unavailable with
         *     `waiting_for_login` while the Mac waits for the admin to log in before Photos can start.
         */
        get: operations["getPhotos"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/apps": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Installers for offline apps and firmware */
        get: operations["listApps"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/tools": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** Offline web tools such as CyberChef */
        get: operations["listTools"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
};
export type webhooks = Record<string, never>;
export type components = {
    schemas: {
        /** Format: date-time */
        Timestamp: string;
        /** Format: date-time */
        NullableTimestamp: string | null;
        /** @description One check that failed or warned, as the portal shows it. */
        SeaworthyIssue: {
            /** @example Photos can start without anyone logged in */
            title: string;
            /** @enum {string} */
            result: "warn" | "fail";
            /** @description What stops working, in plain words. Empty when the run predates this field. */
            impact: string;
        };
        /** Format: int64 */
        Bytes: number;
        NextOffset: number | null;
        SupplyId: string;
        StoreId: string;
        SessionId: string;
        MessageId: string;
        DocumentId: string;
        /**
         * @description The kiwix-serve name of the book without its date, for example `wikipedia_en_medicine_maxi`. It stays the same
         *     when the book is resupplied.
         * @example wikipedia_en_medicine_maxi
         */
        BookId: string;
        /**
         * @description Overture Global Entity Reference System id.
         * @example 3c2b7e1a-8f4d-4b6e-9a5c-1d2e3f4a5b6c
         */
        GersId: string;
        Category: components["schemas"]["catalogCategory"];
        Licence: components["schemas"]["catalogLicence"];
        OvertureTheme: components["schemas"]["catalogOvertureTheme"];
        Location: {
            lat: number;
            lon: number;
        };
        /** @description [west, south, east, north] in WGS 84 degrees. West may be greater than east across the antimeridian. */
        BBox: [
            number,
            number,
            number,
            number
        ];
        /** @enum {string} */
        SectionId: "library" | "maps" | "ask" | "files" | "learn" | "media" | "photos" | "apps" | "tools" | "sources";
        /**
         * @description `not_stowed`: nothing is stowed for it. `coming_later`: a later phase. `service_down`: its service isn't
         *     running. `dock_offline`: its drive isn't mounted. `no_search_index`: maps are stowed but not the search
         *     index. `no_address_index`: the search index has no addresses. `no_model`: no chat model is stowed.
         *     `no_tools_model`: no stowed chat model supports tools. `waiting_for_login`: Photos starts when the admin
         *     logs in to the Mac.
         * @enum {string|null}
         */
        UnavailableReason: "not_stowed" | "coming_later" | "service_down" | "dock_offline" | "no_search_index" | "no_address_index" | "no_model" | "no_tools_model" | "waiting_for_login" | null;
        /**
         * @description `fresh`: checked on schedule. `due`: the next check time has passed. `overdue`: no successful check for more
         *     than twice the check interval. `unknown`: never checked, or the schedule is manual.
         * @enum {string}
         */
        Freshness: "fresh" | "due" | "overdue" | "unknown";
        /**
         * @description `ready`: serving. `updating`: serving while a resupply runs. `offline`: its dock is not mounted.
         * @enum {string}
         */
        ServingState: "ready" | "updating" | "offline";
        /** @enum {string} */
        ConnectivityState: "online" | "degraded" | "captive" | "offline" | "no_network";
        /** @enum {string} */
        EmergencyGroup: "hospital" | "urgent_care" | "pharmacy" | "doctor" | "shelter" | "police" | "fire_station" | "water" | "food" | "grocery" | "fuel" | "hardware" | "lodging" | "community_centre";
        /**
         * @description Overture division subtypes. The search index keeps the ones present in the region.
         * @enum {string}
         */
        DivisionSubtype: "country" | "dependency" | "macroregion" | "region" | "macrocounty" | "county" | "localadmin" | "locality" | "borough" | "macrohood" | "neighborhood" | "microhood";
        /** @description RFC 9457 problem details. */
        Problem: {
            /**
             * Format: uri
             * @example urn:snug-harbor:problem:section_unavailable
             */
            type: string;
            title: string;
            status: number;
            detail?: string;
            instance?: string;
            /**
             * @description The problem code from the table in the API description.
             * @example section_unavailable
             */
            code: string;
            /** @description Field errors for `invalid_params`. */
            errors?: {
                /** @description JSON Pointer into the request body, or the name of a query parameter. */
                pointer: string;
                message: string;
            }[];
            /** @description For `section_unavailable`. */
            section?: components["schemas"]["SectionId"];
            /** @description For `section_unavailable`, and for `uploads_disabled` (`disabled` or `no_embedding_model`). */
            reason?: string;
        };
        Status: {
            /** @constant */
            name: "Snug Harbor";
            /** @description The Bonjour name actually registered, for example `harbor.local` or `harbor-2.local`. */
            hostname: string;
            /** @description The harbord version. */
            version: string;
            /** @description The Mac's clock, so clients with no internet time can show "as of". */
            time: components["schemas"]["Timestamp"];
            /**
             * @description IANA time zone of the Mac.
             * @example America/New_York
             */
            timezone: string;
            /**
             * @description Addresses LAN devices can use, Bonjour name first, for display and the QR code.
             * @example [
             *       "http://harbor.local/",
             *       "http://192.168.1.20/"
             *     ]
             */
            urls: string[];
            connectivity: {
                state: components["schemas"]["ConnectivityState"];
                since: components["schemas"]["Timestamp"];
            };
            sharing: {
                enabled: boolean;
                /**
                 * @description `auto` when sharing turned on because the internet was down.
                 * @enum {string|null}
                 */
                enabled_by: "user" | "auto" | null;
                enabled_at: components["schemas"]["NullableTimestamp"];
            };
            /** @description The latest `full` or `offline_drill` seaworthiness run. */
            seaworthy: {
                /** @enum {string|null} */
                result: "passed" | "warned" | "failed" | null;
                /** @enum {string|null} */
                level: "full" | "offline_drill" | null;
                finished_at: components["schemas"]["NullableTimestamp"];
                /**
                 * @description The checks that failed or warned in that run, failures first, at most five. They carry only a title
                 *     and what it affects: the admin's messages can name files and carry error text, so they stay in the
                 *     Mac app. Empty when the run passed.
                 */
                issues: components["schemas"]["SeaworthyIssue"][];
                /** @description How many checks failed or warned in all, which can be more than `issues` lists. */
                issue_count: number;
            };
            stores: {
                /** @description Store entries that are serving or offline. */
                entries: number;
                ready: number;
                updating: number;
                offline: number;
                fresh: number;
                due: number;
                overdue: number;
                bytes: components["schemas"]["Bytes"];
            };
            last_resupply_at: components["schemas"]["NullableTimestamp"];
            /** @description The next scheduled check. */
            next_resupply_at?: components["schemas"]["NullableTimestamp"];
            manifest_version: string | null;
        };
        Section: {
            id: components["schemas"]["SectionId"];
            /** @example Library */
            title: string;
            available: boolean;
            reason: components["schemas"]["UnavailableReason"];
            /**
             * @description The portal's hash route for the section.
             * @example /#/library
             */
            path: string;
            /** @description Store entries shown in the section. */
            item_count: number;
            /** @enum {string} */
            phase: "mvp" | "2" | "3";
        };
        Book: {
            id: components["schemas"]["BookId"];
            /**
             * Format: uuid
             * @description The ZIM file's UUID. Changes with each version.
             */
            uuid: string;
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            title: string;
            description: string;
            /** @description BCP 47 tag of the book's main language. */
            language: string;
            category: components["schemas"]["catalogCategory"];
            tags?: string[];
            article_count: number;
            media_count?: number | null;
            bytes: components["schemas"]["Bytes"];
            /**
             * Format: date
             * @description The ZIM file's date.
             */
            date: string;
            /**
             * @description The book's main page.
             * @example /library/content/wikipedia_en_medicine_maxi/
             */
            url: string;
            /** @example /library/catalog/v2/illustration/6f1d0a8e-0000-0000-0000-000000000000?size=48 */
            icon_url?: string | null;
            /** @description Whether the book has a full-text index. Books without one only get title suggestions. */
            full_text_search: boolean;
            publisher?: string | null;
            /** @description SPDX expression. Full details are on `GET /sources`. */
            licence?: string;
            attribution?: string | null;
            state: components["schemas"]["ServingState"];
        };
        LibraryHit: {
            book_id: components["schemas"]["BookId"];
            book_title: string;
            title: string;
            /** @example /library/content/wikipedia_en_medicine_maxi/A/Hypothermia */
            url: string;
            /** @description Plain text around the match. */
            snippet: string;
            /** @description The snippet as HTML with matched words in `<b>`. Everything else is escaped. */
            snippet_html?: string | null;
            word_count?: number | null;
        };
        LibrarySearchResults: {
            q: string;
            /** @description The language that was searched. */
            lang: string;
            /** @description The books that were searched. */
            books: components["schemas"]["BookId"][];
            /** @description Other languages with stowed books, so the portal can offer to search them. */
            other_languages?: string[];
            /** @description Estimated number of matches. */
            total: number;
            offset: number;
            results: components["schemas"]["LibraryHit"][];
            next_offset: components["schemas"]["NextOffset"];
        };
        LibrarySuggestion: {
            /**
             * @description `article` opens the page. `full_text` runs a library search for the text.
             * @enum {string}
             */
            kind: "article" | "full_text";
            book_id: components["schemas"]["BookId"];
            book_title: string;
            title: string;
            /** @description The page, or for `full_text` the portal route of the search. */
            url: string;
        };
        /** @enum {string} */
        SearchGroupId: "library" | "places" | "addresses" | "divisions" | "documents";
        UnifiedSearchResults: {
            q: string;
            groups: components["schemas"]["SearchGroup"][];
        };
        SearchGroup: components["schemas"]["LibraryGroup"] | components["schemas"]["PlacesGroup"] | components["schemas"]["AddressesGroup"] | components["schemas"]["DivisionsGroup"] | components["schemas"]["DocumentsGroup"];
        SearchGroupBase: {
            group: components["schemas"]["SearchGroupId"];
            available: boolean;
            reason: components["schemas"]["UnavailableReason"];
            /** @description Matches in the group (estimated for the library). */
            total: number;
            /** @description Portal route that shows all results for the group. */
            more_url: string | null;
        };
        LibraryGroup: components["schemas"]["SearchGroupBase"] & {
            /** @constant */
            group: "library";
            lang?: string;
            results: components["schemas"]["LibraryHit"][];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            group: "library";
        };
        PlacesGroup: components["schemas"]["SearchGroupBase"] & {
            /** @constant */
            group: "places";
            results: components["schemas"]["PlaceSummary"][];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            group: "places";
        };
        AddressesGroup: components["schemas"]["SearchGroupBase"] & {
            /** @constant */
            group: "addresses";
            results: components["schemas"]["Address"][];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            group: "addresses";
        };
        DivisionsGroup: components["schemas"]["SearchGroupBase"] & {
            /** @constant */
            group: "divisions";
            results: components["schemas"]["Division"][];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            group: "divisions";
        };
        DocumentsGroup: components["schemas"]["SearchGroupBase"] & {
            /** @constant */
            group: "documents";
            results: components["schemas"]["DocumentHit"][];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            group: "documents";
        };
        DocumentHit: {
            document_id: components["schemas"]["DocumentId"];
            title: string;
            page?: number | null;
            snippet: string;
            /** @description The original file, with `#page=N` for PDFs. */
            url: string;
        };
        MapsInfo: {
            available: boolean;
            reason: components["schemas"]["UnavailableReason"];
            styles: components["schemas"]["MapStyle"][];
            /** @example light */
            default_style: string | null;
            /** @description The world overview, when stowed. */
            overview: components["schemas"]["MapSource"] | null;
            regions: components["schemas"]["MapSource"][];
            /** @description Where the map opens. The first region, or the whole world when only the overview is stowed. */
            view: {
                center: components["schemas"]["Location"];
                zoom: number;
            };
            /** @description The box covering every region, or `null` when only the overview is stowed. */
            bounds: components["schemas"]["BBox"] | null;
            /** @description Attribution lines to show on the map, as plain text. */
            attribution: string[];
            search: {
                available: boolean;
                reason: components["schemas"]["UnavailableReason"];
                places: boolean;
                addresses: boolean;
                divisions: boolean;
                /** @description The Overture release the index was built from. */
                release: string | null;
            };
            /** @description Hillshade and elevation source (Phase 2). `null` until then. */
            terrain?: {
                url: string;
                /** @enum {string} */
                encoding: "terrarium" | "mapbox";
                max_zoom: number;
            } | null;
        };
        MapStyle: {
            /**
             * @example light
             * @example dark
             */
            id: string;
            title: string;
            /** @example /api/v1/maps/styles/light.json */
            url: string;
            default: boolean;
        };
        /** @description A stowed world overview or regional map. */
        MapSource: {
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            /** @enum {string} */
            kind: "overview" | "region";
            /**
             * @description The region's name, or "World" for the overview.
             * @example Massachusetts
             */
            name: string;
            bbox: components["schemas"]["BBox"];
            min_zoom: number;
            max_zoom: number;
            /** @description Overture release, for example `2026-11-18.0`. */
            release: string;
            themes: components["schemas"]["catalogOvertureTheme"][];
            files: {
                theme: components["schemas"]["catalogOvertureTheme"];
                /** @example /maps/data/stk_01JDX0000000000000000000000/base.pmtiles */
                url: string;
                bytes: components["schemas"]["Bytes"];
            }[];
            state: components["schemas"]["ServingState"];
            last_resupplied_at: components["schemas"]["NullableTimestamp"];
        };
        /**
         * @description A MapLibre style document. Only the top-level keys are described here.
         *
         *     `glyphs` and `sprite` are optional, so a client must draw the map without them:
         *
         *     - Without `glyphs`, the portal renders labels with the Noto Sans fonts bundled in it.
         *     - Symbol layers name their icons `harbor-<group>` for places in an emergency group (the group ids from
         *       `GET /places/categories`, for example `harbor-hospital`) and `harbor-pin` for a dropped pin. When there
         *       is no `sprite`, or it lacks one of these icons, the portal draws the icon itself.
         */
        MapStyleDocument: {
            /** @constant */
            version: 8;
            name?: string;
            sources: {
                [key: string]: unknown;
            };
            layers: {
                [key: string]: unknown;
            }[];
            /**
             * @description Present only when the map fonts are stowed. Absent means the portal's bundled Noto Sans.
             * @example http://harbor.local/maps/assets/fonts/{fontstack}/{range}.pbf
             */
            glyphs?: string;
            /**
             * @description Present only when the map icons are stowed. The portal draws any `harbor-*` icon it lacks.
             * @example http://harbor.local/maps/assets/sprites/v4/light
             */
            sprite?: string;
        } & {
            [key: string]: unknown;
        };
        PlaceSummary: {
            id: components["schemas"]["GersId"];
            name: string;
            /** @description Overture primary category, for example `pharmacy`. */
            category: string | null;
            /** @description The category in words, for example "Pharmacy". */
            category_title?: string | null;
            group: components["schemas"]["EmergencyGroup"] | null;
            location: components["schemas"]["Location"];
            /** @description One-line address. */
            address_line: string | null;
            /** @description Overture's confidence that the place exists, 0 to 1. */
            confidence: number;
            /** @description Distance from `lat`/`lon`, when given. */
            distance_m?: number | null;
            /** @description Bearing from `lat`/`lon`, 0 to 360 clockwise from north, when given. */
            bearing_deg?: number | null;
        };
        Place: components["schemas"]["PlaceSummary"] & {
            names: {
                primary: string;
                /** @description Names by BCP 47 language tag. */
                common?: {
                    [key: string]: string;
                };
            };
            categories: {
                primary: string | null;
                alternate: string[];
            };
            address: components["schemas"]["AddressParts"] | null;
            phones: string[];
            /** @description Shown as text; the internet may not be available. */
            websites: string[];
            emails?: string[];
            brand?: {
                name?: string | null;
                wikidata?: string | null;
            } | null;
            /** @description The datasets Overture built the place from. */
            sources: {
                /**
                 * @example meta
                 * @example Microsoft
                 * @example Foursquare
                 */
                dataset: string;
                record_id?: string | null;
            }[];
            release: string;
            /**
             * @description Portal route that shows the place on the map.
             * @example /#/maps?place=3c2b7e1a-8f4d-4b6e-9a5c-1d2e3f4a5b6c
             */
            map_url: string;
        };
        PlaceResults: {
            results: components["schemas"]["PlaceSummary"][];
            total: number;
            offset: number;
            next_offset: components["schemas"]["NextOffset"];
        };
        NearestResults: {
            group: components["schemas"]["EmergencyGroup"];
            origin: components["schemas"]["Location"];
            radius_m: number;
            /** @description Whether the point is inside a stowed region's search index. */
            in_coverage: boolean;
            results: components["schemas"]["PlaceSummary"][];
        };
        PlaceCategories: {
            groups: {
                id: components["schemas"]["EmergencyGroup"];
                /** @example Hospitals */
                title: string;
                count: number;
            }[];
            /** @description Overture categories present in the index, most common first. */
            categories: {
                /** @example pharmacy */
                id: string;
                title: string;
                group: components["schemas"]["EmergencyGroup"] | null;
                count: number;
            }[];
        };
        AddressParts: {
            number?: string | null;
            street?: string | null;
            unit?: string | null;
            postcode?: string | null;
            locality?: string | null;
            region?: string | null;
            /** @description ISO 3166-1 alpha-2. */
            country?: string | null;
            freeform?: string | null;
        };
        Address: components["schemas"]["AddressParts"] & {
            id: components["schemas"]["GersId"];
            /** @description The address on one line, formatted for its country. */
            label: string;
            location: components["schemas"]["Location"];
            distance_m?: number | null;
        };
        AddressResults: {
            results: components["schemas"]["Address"][];
            total: number;
            offset: number;
            next_offset: components["schemas"]["NextOffset"];
        };
        Division: {
            id: components["schemas"]["GersId"];
            name: string;
            subtype: components["schemas"]["DivisionSubtype"];
            country: string;
            /** @description ISO 3166-2 code, when known. */
            region?: string | null;
            /** @description The label point. */
            location: components["schemas"]["Location"];
            bbox: components["schemas"]["BBox"];
            /** @description Containing divisions, nearest first. */
            parents: {
                id: components["schemas"]["GersId"];
                name: string;
                subtype: components["schemas"]["DivisionSubtype"];
            }[];
            distance_m?: number | null;
        };
        DivisionResults: {
            results: components["schemas"]["Division"][];
            total: number;
            offset: number;
            next_offset: components["schemas"]["NextOffset"];
        };
        ReverseResult: {
            location: components["schemas"]["Location"];
            in_coverage: boolean;
            address: components["schemas"]["Address"] | null;
            /** @description Divisions containing the point, smallest first. */
            divisions: components["schemas"]["Division"][];
        };
        /** @enum {string} */
        ToolName: "search_library" | "read_article" | "search_places" | "search_my_docs";
        AskInfo: {
            available: boolean;
            reason: components["schemas"]["UnavailableReason"];
            /** @description The chat model Ask uses. */
            model: {
                /**
                 * @description The Ollama model name.
                 * @example qwen3:8b
                 */
                name: string;
                /** @example Qwen3 8B */
                title: string;
                capabilities: ("completion" | "tools" | "thinking" | "vision" | "embedding")[];
                context_length?: number | null;
            } | null;
            tools: {
                name: components["schemas"]["ToolName"];
                /**
                 * @description False when the content behind the tool isn't stowed (no books, no search index, no documents or no
                 *     embedding model).
                 */
                available: boolean;
                description: string;
            }[];
            uploads: {
                /** @description True when admin `AiSettings.allow_uploads` is on and an embedding model is stowed. */
                allowed: boolean;
                /** @enum {string|null} */
                reason: "disabled" | "no_embedding_model" | null;
                /** @description Admin `AiSettings.upload_max_bytes`. */
                max_bytes: components["schemas"]["Bytes"];
                /** @description Documents per session (admin `AiSettings.uploads_per_session`). */
                max_files: number;
                /**
                 * @example [
                 *       "application/pdf",
                 *       "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
                 *       "application/rtf",
                 *       "text/html",
                 *       "text/markdown",
                 *       "text/plain"
                 *     ]
                 */
                media_types: string[];
            };
            queue: {
                /** @description Requests waiting or generating. */
                depth: number;
                /** @description Admin `AiSettings.max_queue`. */
                max: number;
            };
            /** @description Admin `AiSettings.max_tool_rounds`. */
            max_tool_rounds: number;
            /** @description Sessions are deleted after this many days without use (admin `AiSettings.session_retention_days`). */
            retention_days: number;
        };
        /** @enum {string} */
        AskSessionState: "idle" | "queued" | "generating";
        AskSessionSummary: {
            id: components["schemas"]["SessionId"];
            /** @description Set by the client, or the start of the first question. */
            title: string;
            state: components["schemas"]["AskSessionState"];
            message_count: number;
            /** @description The start of the last answer. */
            preview?: string | null;
            created_at: components["schemas"]["Timestamp"];
            updated_at: components["schemas"]["Timestamp"];
        };
        AskSession: components["schemas"]["AskSessionSummary"] & {
            /** @description Oldest first. */
            messages: components["schemas"]["Message"][];
            documents: components["schemas"]["Document"][];
            /** @description When the session will be deleted if it isn't used again. */
            expires_at: components["schemas"]["Timestamp"];
        };
        AskSessionCreate: {
            title?: string;
        };
        AskSessionPatch: {
            title: string;
        };
        MessageCreate: {
            content: string;
            /** @description Tools the model may use for this answer. Defaults to every available tool; `[]` turns tools off. */
            tools?: components["schemas"]["ToolName"][];
            /**
             * @description Ask a thinking-capable model to show its reasoning. Ignored by other models.
             * @default false
             */
            think?: boolean;
        };
        /**
         * @description User messages are always `complete`.
         * @enum {string}
         */
        MessageState: "queued" | "generating" | "complete" | "stopped" | "failed";
        Message: {
            id: components["schemas"]["MessageId"];
            /** @enum {string} */
            role: "user" | "assistant";
            /** @description Markdown. Citations appear as `[n]`, matching `citations[].n`. */
            content: string;
            /** @description The model's reasoning, when requested and supported. */
            thinking?: string | null;
            state: components["schemas"]["MessageState"];
            /** @description Ollama model name, for assistant messages. */
            model?: string | null;
            created_at: components["schemas"]["Timestamp"];
            finished_at: components["schemas"]["NullableTimestamp"];
            citations: components["schemas"]["Citation"][];
            tool_calls: components["schemas"]["ToolCall"][];
            usage?: {
                prompt_tokens?: number;
                completion_tokens?: number;
                duration_ms?: number;
                tokens_per_second?: number;
            } | null;
            /** @description Why the answer failed. */
            error?: components["schemas"]["Problem"] | null;
        };
        Citation: {
            /** @description The number used in the answer, starting at 1. */
            n: number;
            /** @enum {string} */
            kind: "library" | "place" | "address" | "document";
            title: string;
            /**
             * @description A local link, by `kind`:
             *
             *     - `library`: the kiwix-serve page, `/library/content/{book_id}/...`. To open it inside the portal's
             *       reader, link to `/#/library/read?url=<url>&title=<title>`.
             *     - `place`: the portal map route `/#/maps?place=<place_id>`.
             *     - `address`: the portal map route `/#/maps?lat=<lat>&lon=<lon>&zoom=<zoom>&label=<address>`.
             *     - `document`: the document's content URL, with `#page=N` for PDFs.
             *
             *     Route values are URL-encoded. See [Portal deep links](README.md#portal-deep-links).
             * @example /#/maps?place=3c2b7e1a-8f4d-4b6e-9a5c-1d2e3f4a5b6c
             */
            url: string;
            snippet?: string | null;
            /** @description The book's title, the place's category or the document's file name. */
            source_title?: string | null;
            book_id?: components["schemas"]["BookId"] | null;
            place_id?: components["schemas"]["GersId"] | null;
            document_id?: components["schemas"]["DocumentId"] | null;
            page?: number | null;
            location?: components["schemas"]["Location"] | null;
        };
        ToolCall: {
            id: string;
            name: components["schemas"]["ToolName"];
            /** @description The arguments the model passed, for example `{"query": "treat hypothermia", "limit": 5}`. */
            arguments: {
                [key: string]: unknown;
            };
            round: number;
            /** @enum {string} */
            state: "running" | "ok" | "error";
            /** @description A short description of the result, for example "5 articles". */
            summary?: string | null;
            result_count?: number | null;
            duration_ms?: number | null;
            error?: string | null;
        };
        /** @enum {string} */
        AskEventType: "queued" | "start" | "thinking" | "token" | "tool_call" | "tool_result" | "citation" | "done" | "error";
        /** @description The `data` of one server-sent event. `type` matches the event's `event:` line. */
        AskEvent: components["schemas"]["QueuedEvent"] | components["schemas"]["StartEvent"] | components["schemas"]["ThinkingEvent"] | components["schemas"]["TokenEvent"] | components["schemas"]["ToolCallEvent"] | components["schemas"]["ToolResultEvent"] | components["schemas"]["CitationEvent"] | components["schemas"]["DoneEvent"] | components["schemas"]["ErrorEvent"];
        AskEventBase: {
            type: components["schemas"]["AskEventType"];
            /** @description The assistant message being generated. */
            message_id: components["schemas"]["MessageId"];
        };
        /** @description Sent while the request waits behind others, and again when its position changes. */
        QueuedEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "queued";
            /** @description 1 means next. */
            position: number;
            depth: number;
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "queued";
        };
        /** @description Generation has started. */
        StartEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "start";
            user_message_id: components["schemas"]["MessageId"];
            model: string;
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "start";
        };
        /** @description A piece of the model's reasoning, to append. */
        ThinkingEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "thinking";
            text: string;
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "thinking";
        };
        /** @description A piece of the answer, to append. */
        TokenEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "token";
            text: string;
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "token";
        };
        /** @description The model called a tool. `call.state` is `running`. */
        ToolCallEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "tool_call";
            call: components["schemas"]["ToolCall"];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "tool_call";
        };
        /** @description A tool finished. `call.state` is `ok` or `error`. */
        ToolResultEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "tool_result";
            call: components["schemas"]["ToolCall"];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "tool_result";
        };
        /** @description A source the answer can cite as `[n]`. */
        CitationEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "citation";
            citation: components["schemas"]["Citation"];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "citation";
        };
        /** @description The answer is finished or stopped. `message` is the stored message. The stream ends. */
        DoneEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "done";
            message: components["schemas"]["Message"];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "done";
        };
        /** @description The answer failed, for example because Ollama stopped. The message is stored as `failed`. The stream ends. */
        ErrorEvent: components["schemas"]["AskEventBase"] & {
            /** @constant */
            type: "error";
            problem: components["schemas"]["Problem"];
        } & {
            /**
             * @description discriminator enum property added by openapi-typescript
             * @enum {string}
             */
            type: "error";
        };
        Document: {
            id: components["schemas"]["DocumentId"];
            /**
             * @description `library` documents come from the admin; `session` documents belong to one Ask session.
             * @enum {string}
             */
            scope: "library" | "session";
            /** @description For session documents. */
            session_id?: components["schemas"]["SessionId"] | null;
            title: string;
            filename: string;
            /** @example application/pdf */
            media_type: string;
            bytes: components["schemas"]["Bytes"];
            pages?: number | null;
            /** @enum {string} */
            state: "processing" | "ready" | "failed";
            error?: string | null;
            uploaded_at: components["schemas"]["Timestamp"];
            /**
             * @description The original file.
             * @example /api/v1/documents/doc_01JDX0000000000000000000000/content
             */
            url: string;
        };
        FileList: {
            /** @description The store entries the files come from, with totals (not affected by `q`). */
            collections: {
                store_id: components["schemas"]["StoreId"];
                supply_id: components["schemas"]["SupplyId"];
                /** @example OpenStax textbooks */
                title: string;
                category: components["schemas"]["catalogCategory"];
                file_count: number;
                bytes: components["schemas"]["Bytes"];
            }[];
            files: components["schemas"]["FileEntry"][];
            total: number;
            offset: number;
            next_offset: components["schemas"]["NextOffset"];
        };
        FileEntry: {
            /** @description Opaque id, stable while the file exists. */
            id: string;
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            /** @example Anatomy and Physiology 2e */
            title: string;
            filename: string;
            /** @example /files/stk_01JDX0000000000000000000000/anatomy-and-physiology-2e.pdf */
            url: string;
            bytes: components["schemas"]["Bytes"];
            media_type: string;
            category: components["schemas"]["catalogCategory"];
            tags?: string[];
            language?: string | null;
            /** @description The file's own licence, for items whose files carry different licences. */
            licence?: components["schemas"]["catalogLicence"] | null;
            updated_at?: components["schemas"]["NullableTimestamp"];
        };
        Source: {
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            title: string;
            summary?: string | null;
            category: components["schemas"]["catalogCategory"];
            /** @description Where the item appears in the portal. `null` for runtimes. */
            section: components["schemas"]["SectionId"] | null;
            publisher: string | null;
            /** Format: uri */
            homepage: string | null;
            variant: string;
            variant_title?: string | null;
            /** @description The region name, for items stowed for a region. */
            region?: string | null;
            version: string | null;
            bytes: components["schemas"]["Bytes"];
            state: components["schemas"]["ServingState"];
            freshness: components["schemas"]["Freshness"];
            last_checked_at?: components["schemas"]["NullableTimestamp"];
            last_resupplied_at: components["schemas"]["NullableTimestamp"];
            licence: components["schemas"]["catalogLicence"];
            attribution: string;
            source_code?: components["schemas"]["SourceCode"];
            /** @description Where to see the item in the portal, if anywhere. */
            url?: string | null;
        };
        /** @description Source code for the exact stowed version of a GPL, LGPL or AGPL item. Present only for those items. When the upstream archive is at most 50 MB, Snug Harbor stows it with the item and `archive_url` serves it from this server; larger archives are linked only. */
        SourceCode: {
            /**
             * Format: uri
             * @description The upstream source archive for this version.
             * @example https://download.kiwix.org/release/kiwix-tools/kiwix-tools-3.8.2.tar.xz
             */
            url: string;
            /**
             * @description The stowed copy of the archive, or `null` when it isn't stowed.
             * @example /files/stk_01JDX0000000000000000000000/source/runtime-kiwix-tools-3.8.2-source.tar.xz
             */
            archive_url: string | null;
            /** @description Size of the stowed copy, or `null` when it isn't stowed. */
            archive_bytes: components["schemas"]["Bytes"] | null;
        };
        LearnChannel: {
            /** @description Kolibri channel id. */
            id: string;
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            title: string;
            description: string;
            language: string | null;
            /** @example /learn/en/learn/#/topics/c9d7f950ab6b5a1199e3d6c10d7f0103 */
            url: string;
            thumbnail_url?: string | null;
        };
        MediaLibrary: {
            id: string;
            title: string;
            /** @enum {string} */
            kind: "photos" | "videos" | "music" | "books" | "mixed";
            /** @description Titles in the library (films, series, albums, books), not files. */
            item_count: number;
            /**
             * @description The library in Jellyfin's web app.
             * @example /media/web/#/movies?topParentId=0123456789abcdef&collectionType=movies
             */
            url: string;
        };
        AppDownload: {
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            /** @example Organic Maps */
            title: string;
            /** @enum {string} */
            platform: "android" | "ios" | "macos" | "windows" | "linux" | "firmware";
            version: string;
            filename: string;
            bytes: components["schemas"]["Bytes"];
            /** @example /files/stk_01JDX0000000000000000000000/organicmaps.apk */
            url: string;
            sha256: string;
            /** @description Markdown install notes, for example allowing installs from unknown sources on Android. */
            instructions?: string | null;
            licence: components["schemas"]["catalogLicence"];
            source_code?: components["schemas"]["SourceCode"];
        };
        WebTool: {
            store_id: components["schemas"]["StoreId"];
            supply_id: components["schemas"]["SupplyId"];
            /** @example CyberChef */
            title: string;
            description: string;
            /** @example /tools/cyberchef/ */
            url: string;
        };
        /** @enum {string} */
        catalogCategory: "reference" | "medical" | "survival" | "food-agriculture" | "repair-diy" | "education" | "books" | "computing" | "communications" | "language" | "maps" | "ai" | "media" | "apps" | "runtime";
        /** @enum {string} */
        catalogOvertureTheme: "addresses" | "base" | "buildings" | "divisions" | "places" | "transportation";
        catalogLicence: {
            /** @description SPDX licence expression. Use LicenseRef-<name> for licences without an SPDX id. For collections whose parts carry different licences, join them with AND and set 'varies'. */
            spdx: string;
            name: string;
            /** Format: uri */
            url: string;
            /**
             * @description True when individual files carry their own licence (recorded per file at stock time).
             * @default false
             */
            varies?: boolean;
            /**
             * @description True while the redistribution terms are still being confirmed. Snug Harbor only downloads from the publisher, but the item is flagged in the catalog until the review is done.
             * @default false
             */
            review?: boolean;
            notes?: string;
        };
    };
    responses: {
        /** @description No such resource, or it belongs to another client (`not_found`) */
        NotFound: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The `harbor_client` cookie is missing (`client_required`). This response sets it. */
        ClientRequired: {
            headers: {
                "Set-Cookie"?: string;
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The request came from another origin (`cross_origin`), or uploads are off (`uploads_disabled`) */
        Forbidden: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The session is busy (`session_busy`) or has too many documents (`document_limit`) */
        Conflict: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description A value is invalid (`invalid_params`) */
        InvalidParams: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The upload is too large (`file_too_large`) */
        TooLarge: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The upload's format can't be read (`unsupported_media_type`) */
        UnsupportedMediaType: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description Too many requests (`rate_limited`) */
        RateLimited: {
            headers: {
                "Retry-After": components["headers"]["RetryAfter"];
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description Nothing is stowed for this section or its service is down (`section_unavailable`) */
        SectionUnavailable: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description Ask has no usable model or Ollama is down (`section_unavailable`), or the queue is full (`queue_full`) */
        AskUnavailable: {
            headers: {
                "Retry-After": components["headers"]["RetryAfter"];
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The operation belongs to a later phase (`not_implemented`) */
        NotImplemented: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/problem+json": components["schemas"]["Problem"];
            };
        };
        /** @description The original file, with `Content-Disposition` set to `inline` and its file name */
        DocumentFile: {
            headers: {
                "Content-Disposition"?: string;
                [name: string]: unknown;
            };
            content: {
                "application/octet-stream": string;
            };
        };
    };
    parameters: {
        Q: string;
        RequiredQ: string;
        /** @description Latitude to rank results by distance from. */
        Lat: number;
        /** @description Longitude to rank results by distance from. Required when `lat` is given. */
        Lon: number;
        RequiredLat: number;
        RequiredLon: number;
        /** @description Only results inside `west,south,east,north`. West may be greater than east across the antimeridian. */
        BBox: string;
        /** @description BCP 47 language tag. */
        Lang: string;
        Limit: number;
        Offset: number;
        BookId: components["schemas"]["BookId"];
        SessionId: components["schemas"]["SessionId"];
        DocumentId: components["schemas"]["DocumentId"];
    };
    requestBodies: never;
    headers: {
        /** @description Seconds to wait before retrying. */
        RetryAfter: number;
    };
    pathItems: never;
};
export type $defs = Record<string, never>;
export interface operations {
    getStatus: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Status */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Status"];
                };
            };
        };
    };
    listSections: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Every section, in display order, including those that are unavailable */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        sections: components["schemas"]["Section"][];
                    };
                };
            };
        };
    };
    listBooks: {
        parameters: {
            query?: {
                /** @description BCP 47 language tag. */
                lang?: components["parameters"]["Lang"];
                /** @description Only books from supplies in this category. */
                category?: components["schemas"]["catalogCategory"];
                /** @description Only books whose title or description contains this text. */
                q?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Books, sorted by title */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        books: components["schemas"]["Book"][];
                        /** @description Languages of the stowed books with a count, for the language picker. */
                        languages: {
                            lang: string;
                            count: number;
                        }[];
                    };
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    getBook: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                book_id: components["parameters"]["BookId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The book */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Book"];
                };
            };
            404: components["responses"]["NotFound"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    searchLibrary: {
        parameters: {
            query: {
                q: components["parameters"]["RequiredQ"];
                /** @description Comma-separated book ids to search. They must share a language. */
                books?: string[];
                /** @description BCP 47 language tag. */
                lang?: components["parameters"]["Lang"];
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Matching pages */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LibrarySearchResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    suggestLibrary: {
        parameters: {
            query: {
                q: components["parameters"]["RequiredQ"];
                book?: string;
                /** @description BCP 47 language tag. */
                lang?: components["parameters"]["Lang"];
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Suggestions */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        suggestions: components["schemas"]["LibrarySuggestion"][];
                    };
                };
            };
            404: components["responses"]["NotFound"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    search: {
        parameters: {
            query: {
                q: components["parameters"]["RequiredQ"];
                /** @description Comma-separated groups to search. Defaults to every group. */
                groups?: components["schemas"]["SearchGroupId"][];
                /** @description Latitude to rank results by distance from. */
                lat?: components["parameters"]["Lat"];
                /** @description Longitude to rank results by distance from. Required when `lat` is given. */
                lon?: components["parameters"]["Lon"];
                /** @description BCP 47 language tag. */
                lang?: components["parameters"]["Lang"];
                /** @description Results per group. */
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Results per group, in the order requested */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UnifiedSearchResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
        };
    };
    getMaps: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Maps */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MapsInfo"];
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    getMapStyle: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                style_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The style */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MapStyleDocument"];
                };
            };
            404: components["responses"]["NotFound"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    searchPlaces: {
        parameters: {
            query?: {
                q?: components["parameters"]["Q"];
                /** @description Latitude to rank results by distance from. */
                lat?: components["parameters"]["Lat"];
                /** @description Longitude to rank results by distance from. Required when `lat` is given. */
                lon?: components["parameters"]["Lon"];
                /** @description Only results inside `west,south,east,north`. West may be greater than east across the antimeridian. */
                bbox?: components["parameters"]["BBox"];
                /** @description An Overture place category, for example `pharmacy`. */
                category?: string;
                group?: components["schemas"]["EmergencyGroup"];
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Matching places */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PlaceResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    nearestPlaces: {
        parameters: {
            query: {
                lat: components["parameters"]["RequiredLat"];
                lon: components["parameters"]["RequiredLon"];
                group: components["schemas"]["EmergencyGroup"];
                radius_m?: number;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The nearest places */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NearestResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    listPlaceCategories: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Groups and categories with counts */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PlaceCategories"];
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    getPlace: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Overture GERS id. */
                place_id: components["schemas"]["GersId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The place */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Place"];
                };
            };
            404: components["responses"]["NotFound"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    searchAddresses: {
        parameters: {
            query: {
                q: components["parameters"]["RequiredQ"];
                /** @description Latitude to rank results by distance from. */
                lat?: components["parameters"]["Lat"];
                /** @description Longitude to rank results by distance from. Required when `lat` is given. */
                lon?: components["parameters"]["Lon"];
                /** @description Only results inside `west,south,east,north`. West may be greater than east across the antimeridian. */
                bbox?: components["parameters"]["BBox"];
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Matching addresses */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AddressResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    reverseGeocode: {
        parameters: {
            query: {
                lat: components["parameters"]["RequiredLat"];
                lon: components["parameters"]["RequiredLon"];
                radius_m?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The nearest address and the containing divisions */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ReverseResult"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    searchDivisions: {
        parameters: {
            query: {
                q: components["parameters"]["RequiredQ"];
                /** @description Only divisions of this subtype. */
                subtype?: components["schemas"]["DivisionSubtype"];
                /** @description Latitude to rank results by distance from. */
                lat?: components["parameters"]["Lat"];
                /** @description Longitude to rank results by distance from. Required when `lat` is given. */
                lon?: components["parameters"]["Lon"];
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Matching divisions */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DivisionResults"];
                };
            };
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    getAsk: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Ask status. Returned even when Ask is unavailable, with `available` false and a reason. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AskInfo"];
                };
            };
        };
    };
    listAskSessions: {
        parameters: {
            query?: {
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Sessions, most recently used first */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        sessions: components["schemas"]["AskSessionSummary"][];
                        total: number;
                        next_offset: components["schemas"]["NextOffset"];
                    };
                };
            };
            401: components["responses"]["ClientRequired"];
        };
    };
    createAskSession: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: {
            content: {
                "application/json": components["schemas"]["AskSessionCreate"];
            };
        };
        responses: {
            /** @description The new, empty session */
            201: {
                headers: {
                    Location?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AskSession"];
                };
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
        };
    };
    getAskSession: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The session */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AskSession"];
                };
            };
            401: components["responses"]["ClientRequired"];
            404: components["responses"]["NotFound"];
        };
    };
    deleteAskSession: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
        };
    };
    updateAskSession: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AskSessionPatch"];
            };
        };
        responses: {
            /** @description The session */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AskSession"];
                };
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
            422: components["responses"]["InvalidParams"];
        };
    };
    sendAskMessage: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["MessageCreate"];
            };
        };
        responses: {
            /** @description The answer as a stream of events. Each `data:` line is one AskEvent. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "text/event-stream": components["schemas"]["AskEvent"];
                };
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
            409: components["responses"]["Conflict"];
            422: components["responses"]["InvalidParams"];
            429: components["responses"]["RateLimited"];
            503: components["responses"]["AskUnavailable"];
        };
    };
    streamAskMessage: {
        parameters: {
            query?: never;
            header?: {
                "Last-Event-ID"?: string;
            };
            path: {
                session_id: components["parameters"]["SessionId"];
                /** @description The assistant message's id, from the `start` event. */
                message_id: components["schemas"]["MessageId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The answer as a stream of events. Each `data:` line is one AskEvent. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "text/event-stream": components["schemas"]["AskEvent"];
                };
            };
            401: components["responses"]["ClientRequired"];
            404: components["responses"]["NotFound"];
        };
    };
    stopAskMessage: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Stopped, or nothing was running */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
        };
    };
    listSessionDocuments: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Documents */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        documents: components["schemas"]["Document"][];
                    };
                };
            };
            401: components["responses"]["ClientRequired"];
            404: components["responses"]["NotFound"];
        };
    };
    uploadSessionDocument: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "multipart/form-data": {
                    file: string;
                    title?: string;
                };
            };
        };
        responses: {
            /** @description The document, usually still processing */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Document"];
                };
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
            409: components["responses"]["Conflict"];
            413: components["responses"]["TooLarge"];
            415: components["responses"]["UnsupportedMediaType"];
            429: components["responses"]["RateLimited"];
        };
    };
    getSessionDocument: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The document */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Document"];
                };
            };
            401: components["responses"]["ClientRequired"];
            404: components["responses"]["NotFound"];
        };
    };
    deleteSessionDocument: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            401: components["responses"]["ClientRequired"];
            403: components["responses"]["Forbidden"];
            404: components["responses"]["NotFound"];
        };
    };
    getSessionDocumentContent: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                session_id: components["parameters"]["SessionId"];
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            200: components["responses"]["DocumentFile"];
            401: components["responses"]["ClientRequired"];
            404: components["responses"]["NotFound"];
        };
    };
    listDocuments: {
        parameters: {
            query?: {
                /** @description Only documents whose title or file name contains this text. */
                q?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Documents, sorted by title */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        documents: components["schemas"]["Document"][];
                    };
                };
            };
        };
    };
    getDocument: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The document */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Document"];
                };
            };
            404: components["responses"]["NotFound"];
        };
    };
    getDocumentContent: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                document_id: components["parameters"]["DocumentId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            200: components["responses"]["DocumentFile"];
            404: components["responses"]["NotFound"];
        };
    };
    listFiles: {
        parameters: {
            query?: {
                store_id?: components["schemas"]["StoreId"];
                category?: components["schemas"]["catalogCategory"];
                /** @description Only files whose title or file name contains this text. */
                q?: string;
                limit?: components["parameters"]["Limit"];
                offset?: components["parameters"]["Offset"];
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Files and their collections */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FileList"];
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    listSources: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Sources, grouped by category and sorted by title */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        sources: components["schemas"]["Source"][];
                    };
                };
            };
        };
    };
    listLearnChannels: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Channels */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        channels: components["schemas"]["LearnChannel"][];
                    };
                };
            };
            501: components["responses"]["NotImplemented"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    listMediaLibraries: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Libraries */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        libraries: components["schemas"]["MediaLibrary"][];
                        /**
                         * @description Jellyfin's web app.
                         * @example /media/web/
                         */
                        web_url: string;
                        /**
                         * @description The server addresses to enter in the Jellyfin apps, the Bonjour name first. They work while
                         *     sharing is on.
                         * @example [
                         *       "http://harbor.local/media",
                         *       "http://192.168.1.20/media"
                         *     ]
                         */
                        server_urls: string[];
                    };
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    getPhotos: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The Immich addresses */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        /**
                         * @description The server addresses to open in a browser or enter in the Immich apps, the Bonjour name first.
                         *     They work while sharing is on.
                         * @example [
                         *       "http://harbor.local:2283",
                         *       "http://192.168.1.20:2283"
                         *     ]
                         */
                        server_urls: string[];
                        /** @example 2283 */
                        port: number;
                    };
                };
            };
            503: components["responses"]["SectionUnavailable"];
        };
    };
    listApps: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Apps */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        apps: components["schemas"]["AppDownload"][];
                    };
                };
            };
            501: components["responses"]["NotImplemented"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
    listTools: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Tools */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        tools: components["schemas"]["WebTool"][];
                    };
                };
            };
            501: components["responses"]["NotImplemented"];
            503: components["responses"]["SectionUnavailable"];
        };
    };
}
