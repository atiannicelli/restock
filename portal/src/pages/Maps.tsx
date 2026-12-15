import type { StyleSpecification } from '@maplibre/maplibre-gl-style-spec';
import type { FeatureCollection, Point } from 'geojson';
import type { GeoJSONSource, LngLatBoundsLike, MapGeoJSONFeature, PaddingOptions } from 'maplibre-gl';
import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import type { PageProps } from '../app';
import { api, isAbort, isApiError } from '../api/client';
import type {
  Address,
  BBox,
  Division,
  EmergencyGroup,
  MapsInfo,
  NearestResults,
  Place,
  PlaceSummary,
  ReverseResult,
  SearchGroup,
} from '../api/types';
import { Icon } from '../components/Icon';
import { AddressItem, Distance, DivisionItem, PlaceItem, divisionKind } from '../components/Results';
import { Empty, ErrorView, Loading, Unavailable, errorText } from '../components/States';
import { formatDistance, reasonText } from '../lib/format';
import { useAsync, useDocumentTitle, useMediaQuery } from '../lib/hooks';
import { mapCredits } from '../map/credit';
import { createMap, setMapStyle, type MapLibreMap } from '../map/engine';
import { GROUPS, GROUP_ORDER } from '../map/groups';
import { GroupIcon, ICON_PREFIX } from '../map/icons';
import { readParams, type MapParams } from '../map/params';
import { overlayFont } from '../map/style';
import { currentRoute, navigate, type Params } from '../router';

const OVERLAY = 'harbor-overlay';
const STYLE_KEY = 'harbor.map-style';
const PLACE_LAYER = /-place-(emergency|label|dot)$/;

type PinKind = 'place' | 'address' | 'division' | 'point' | 'me';

interface Pin {
  id: string;
  kind: PinKind;
  lat: number;
  lon: number;
  name: string;
  selected?: boolean;
}

interface Me {
  lat: number;
  lon: number;
}

type Panel =
  | { kind: 'idle' }
  | { kind: 'loading'; label: string }
  | { kind: 'error'; error: unknown }
  | { kind: 'search'; q: string; groups: SearchGroup[] }
  | { kind: 'nearest'; group: EmergencyGroup; near: string; result: NearestResults }
  | { kind: 'place'; place: Place }
  | { kind: 'point'; lat: number; lon: number; label: string | null; reverse: ReverseResult | null; error?: unknown }
  | { kind: 'area'; label: string; bbox: BBox };

type Camera = { center: [number, number]; zoom: number } | { bounds: BBox };

function humanize(category: string | null | undefined): string {
  if (!category) return 'Place';
  const text = category.replace(/_/g, ' ');
  return text.charAt(0).toUpperCase() + text.slice(1);
}

function formatCoords(lat: number, lon: number): string {
  return `${lat.toFixed(5)}, ${lon.toFixed(5)}`;
}

function inBox(lon: number, lat: number, [w, s, e, n]: BBox): boolean {
  return lon >= w && lon <= e && lat >= s && lat <= n;
}

function bboxCenter([w, s, e, n]: BBox): { lat: number; lon: number } {
  return { lat: (s + n) / 2, lon: (w + e) / 2 };
}

function pinsFeatureCollection(pins: Pin[]): FeatureCollection<Point> {
  return {
    type: 'FeatureCollection',
    features: pins.map((pin) => ({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: [pin.lon, pin.lat] },
      properties: { id: pin.id, kind: pin.kind, name: pin.name, selected: Boolean(pin.selected) },
    })),
  };
}

function isDarkStyle(style: StyleSpecification, id: string): boolean {
  const meta = style.metadata as Record<string, unknown> | undefined;
  return meta?.['restock:theme'] === 'dark' || /dark/i.test(id);
}

function addOverlay(map: MapLibreMap, pins: Pin[], dark: boolean): void {
  const data = pinsFeatureCollection(pins);
  const source = map.getSource<GeoJSONSource>(OVERLAY);
  if (source) {
    source.setData(data);
    return;
  }
  map.addSource(OVERLAY, { type: 'geojson', data });
  map.addLayer({
    id: `${OVERLAY}-me`,
    type: 'circle',
    source: OVERLAY,
    filter: ['==', ['get', 'kind'], 'me'],
    paint: {
      'circle-radius': 8,
      'circle-color': '#1a73e8',
      'circle-stroke-color': '#ffffff',
      'circle-stroke-width': 3,
    },
  });
  map.addLayer({
    id: `${OVERLAY}-pins`,
    type: 'symbol',
    source: OVERLAY,
    filter: ['!=', ['get', 'kind'], 'me'],
    layout: {
      'icon-image': ['case', ['get', 'selected'], `${ICON_PREFIX}pin-selected`, `${ICON_PREFIX}pin`],
      'icon-anchor': 'bottom',
      'icon-allow-overlap': true,
      'icon-ignore-placement': true,
      'symbol-sort-key': ['case', ['get', 'selected'], 0, 1],
      'symbol-z-order': 'source',
      'text-field': ['get', 'name'],
      'text-font': overlayFont(map.getStyle()),
      'text-size': 12,
      'text-anchor': 'top',
      'text-offset': [0, 0.3],
      'text-max-width': 10,
      'text-optional': true,
    },
    paint: {
      'text-color': dark ? '#f2f2f2' : '#1b1b1b',
      'text-halo-color': dark ? '#111418' : '#ffffff',
      'text-halo-width': 1.6,
    },
  });
}

function initialStyleId(info: MapsInfo, requested: string, prefersDark: boolean): string {
  const ids = info.styles.map((s) => s.id);
  if (requested && ids.includes(requested)) return requested;
  let saved: string | null;
  try {
    saved = localStorage.getItem(STYLE_KEY);
  } catch {
    saved = null;
  }
  if (saved && ids.includes(saved)) return saved;
  if (prefersDark && ids.includes('dark')) return 'dark';
  return info.default_style || ids[0] || '';
}

export default function Maps({ route }: PageProps) {
  const params = useMemo(() => readParams(route.params), [route.params.toString()]);
  const prefersDark = useMediaQuery('(prefers-color-scheme: dark)');
  const info = useAsync((signal) => api.maps(signal), []);
  const [styleId, setStyleId] = useState('');
  const [styleError, setStyleError] = useState<unknown>(null);
  const [panel, setPanel] = useState<Panel>({ kind: 'idle' });
  const [me, setMe] = useState<Me | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [coverageNote, setCoverageNote] = useState<string | null>(null);
  const [collapsed, setCollapsed] = useState(false);
  const [styleMenu, setStyleMenu] = useState(false);
  const [q, setQ] = useState(params.q);
  const [mapReady, setMapReady] = useState(false);

  const canvasRef = useRef<HTMLDivElement>(null);
  const panelRef = useRef<HTMLElement>(null);
  const mapRef = useRef<MapLibreMap | null>(null);
  const pinsRef = useRef<Pin[]>([]);
  const darkRef = useRef(false);
  const cameraRef = useRef<Camera | null>(null);
  const backRef = useRef<Params | null>(null);
  const noticeTimer = useRef<number | undefined>(undefined);
  const meRef = useRef<Me | null>(null);
  meRef.current = me;

  const data = info.data;
  const searchInfo = data?.search;
  const title =
    panel.kind === 'place' ? panel.place.name : panel.kind === 'search' ? `“${panel.q}” on the map` : 'Maps';
  useDocumentTitle(title);

  useEffect(() => setQ(params.q), [params.q]);

  function flash(message: string, ms = 5000) {
    setNotice(message);
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(null), ms);
  }

  function padding(): PaddingOptions {
    const fallback = { top: 48, bottom: 48, left: 48, right: 64 };
    const box = canvasRef.current?.getBoundingClientRect();
    const sheet = panelRef.current?.getBoundingClientRect();
    if (!box || !sheet || !box.height) return fallback;
    if (sheet.width >= box.width - 4) {
      const bottom = Math.max(24, Math.min(box.height * 0.6, box.bottom - sheet.top + 24));
      return { top: 56, left: 32, right: 32, bottom };
    }
    const left = Math.min(box.width * 0.6, sheet.right - box.left + 32);
    return { top: 48, bottom: 48, left, right: 64 };
  }

  function moveCamera(camera: Camera) {
    const map = mapRef.current;
    if (!map) {
      cameraRef.current = camera;
      return;
    }
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if ('bounds' in camera) {
      map.fitBounds(camera.bounds as LngLatBoundsLike, { padding: padding(), maxZoom: 16, animate: !reduce });
    } else {
      map.easeTo({ center: camera.center, zoom: camera.zoom, padding: padding(), animate: !reduce, duration: 700 });
    }
  }

  function setPins(pins: Pin[]) {
    const at = meRef.current;
    const all = at ? [...pins, { id: 'me', kind: 'me' as const, lat: at.lat, lon: at.lon, name: '' }] : pins;
    pinsRef.current = all;
    const map = mapRef.current;
    if (map?.isStyleLoaded()) addOverlay(map, all, darkRef.current);
  }

  /** Where "nearest" searches start from: the thing on show, then the user, then the middle of the map. */
  function origin(): { lat: number; lon: number; near: string } {
    if (panel.kind === 'place') return { ...panel.place.location, near: panel.place.name };
    if (panel.kind === 'point') return { lat: panel.lat, lon: panel.lon, near: panel.label ?? 'the dropped pin' };
    if (panel.kind === 'area') return { ...bboxCenter(panel.bbox), near: panel.label };
    if (me) return { ...me, near: 'your location' };
    const center = mapRef.current?.getCenter();
    if (center) return { lat: center.lat, lon: center.lng, near: 'the middle of the map' };
    const view = data?.view.center ?? { lat: 0, lon: 0 };
    return { ...view, near: 'the middle of the map' };
  }

  function mapCenter(): { lat: number; lon: number } | undefined {
    const center = mapRef.current?.getCenter();
    if (center) return { lat: Number(center.lat.toFixed(5)), lon: Number(center.lng.toFixed(5)) };
    return data ? data.view.center : undefined;
  }

  function go(next: Params, remember = false) {
    backRef.current = remember ? Object.fromEntries(currentRoute().params.entries()) : null;
    navigate('/maps', next);
  }

  // Choose the style once the stockpile's maps are known.
  useEffect(() => {
    if (!data?.available) return;
    setStyleId((current) => current || initialStyleId(data, params.style, prefersDark));
  }, [data]);

  // Create the map, or swap its style.
  useEffect(() => {
    if (!data?.available || !styleId) return;
    const choice = data.styles.find((s) => s.id === styleId) ?? data.styles[0];
    if (!choice) return;
    const controller = new AbortController();
    setStyleError(null);
    api
      .mapStyle(choice.url, controller.signal)
      .then((doc) => {
        const style = doc as unknown as StyleSpecification;
        darkRef.current = isDarkStyle(style, choice.id);
        const existing = mapRef.current;
        if (existing) {
          setMapStyle(existing, style);
          return;
        }
        if (!canvasRef.current) return;
        const camera = cameraRef.current ?? initialCamera(params, data);
        cameraRef.current = null;
        const map = createMap({
          container: canvasRef.current,
          style,
          ...('bounds' in camera
            ? { bounds: camera.bounds as LngLatBoundsLike, fitBoundsOptions: { padding: 32 } }
            : { center: camera.center, zoom: camera.zoom }),
          minZoom: 0,
          maxZoom: 19,
        });
        mapRef.current = map;
        wireMap(map);
      })
      .catch((err) => {
        if (!isAbort(err)) setStyleError(err);
      });
    return () => controller.abort();
  }, [data, styleId]);

  useEffect(
    () => () => {
      window.clearTimeout(noticeTimer.current);
      mapRef.current?.remove();
      mapRef.current = null;
    },
    [],
  );

  function wireMap(map: MapLibreMap) {
    map.on('style.load', () => addOverlay(map, pinsRef.current, darkRef.current));
    map.once('load', () => {
      setMapReady(true);
      updateCoverage(map);
    });
    map.on('moveend', () => updateCoverage(map));
    map.on('error', (e) => {
      if ('sourceId' in e && e.sourceId) flash("Some map data couldn't be read from the stockpile.");
    });

    const clickable = () =>
      (map.getStyle()?.layers ?? [])
        .filter((l) => l.id === `${OVERLAY}-pins` || PLACE_LAYER.test(l.id))
        .map((l) => l.id);
    const hit = (point: { x: number; y: number }): MapGeoJSONFeature | undefined => {
      const box: [[number, number], [number, number]] = [
        [point.x - 8, point.y - 8],
        [point.x + 8, point.y + 8],
      ];
      return map.queryRenderedFeatures(box, { layers: clickable() })[0];
    };

    map.on('click', (e) => {
      const feature = hit(e.point);
      if (!feature) return;
      const props = feature.properties as Record<string, unknown>;
      const id = typeof props.id === 'string' ? props.id : '';
      if (feature.layer.id === `${OVERLAY}-pins`) {
        const pin = pinsRef.current.find((p) => p.id === id);
        if (!pin || pin.selected) return;
        if (pin.kind === 'place') go({ place: pin.id }, true);
        else go({ lat: pin.lat, lon: pin.lon, label: pin.name, zoom: 18 }, true);
        return;
      }
      if (id) go({ place: id }, true);
    });
    map.on('mousemove', (e) => {
      map.getCanvas().style.cursor = hit(e.point) ? 'pointer' : '';
    });
    map.on('contextmenu', (e) => dropPin(e.lngLat.lat, e.lngLat.lng, map.getZoom()));

    let pressTimer: number | undefined;
    let pressAt: { x: number; y: number } | null = null;
    const cancelPress = () => {
      window.clearTimeout(pressTimer);
      pressAt = null;
    };
    map.on('touchstart', (e) => {
      cancelPress();
      if (e.points.length !== 1) return;
      pressAt = e.point;
      const at = e.lngLat;
      pressTimer = window.setTimeout(() => {
        if (pressAt) dropPin(at.lat, at.lng, map.getZoom());
        pressAt = null;
      }, 550);
    });
    map.on('touchmove', (e) => {
      if (pressAt && Math.hypot(e.point.x - pressAt.x, e.point.y - pressAt.y) > 10) cancelPress();
    });
    map.on('touchend', cancelPress);
    map.on('touchcancel', cancelPress);
    map.on('movestart', (e) => {
      if (e.originalEvent) cancelPress();
    });
  }

  function dropPin(lat: number, lon: number, zoom: number) {
    go({ lat: lat.toFixed(5), lon: lon.toFixed(5), zoom: Math.max(15, Math.round(zoom)) }, true);
  }

  function updateCoverage(map: MapLibreMap) {
    if (!data) return;
    const center = map.getCenter();
    const zoom = map.getZoom();
    const regions = data.regions.filter((r) => r.state !== 'offline');
    const covered = regions.some((r) => inBox(center.lng, center.lat, r.bbox));
    const overviewMax = data.overview?.max_zoom ?? 0;
    if (!covered && zoom > overviewMax + 1) {
      setCoverageNote(
        regions.length
          ? "There's no detailed map stocked for this area, only the world overview."
          : 'Only the world overview is stocked. Add a region in the Snug Harbor app for street detail.',
      );
    } else {
      setCoverageNote(null);
    }
  }

  // Load what the link asks for into the panel.
  useEffect(() => {
    if (!data?.available) return;
    const controller = new AbortController();
    const { signal } = controller;
    const fail = (error: unknown) => {
      if (!isAbort(error)) setPanel({ kind: 'error', error });
    };
    setCollapsed(false);

    if (params.place) {
      setPanel({ kind: 'loading', label: 'Loading the place…' });
      api
        .place(params.place, signal)
        .then((place) => {
          setPanel({ kind: 'place', place });
          setPins([{ id: place.id, kind: 'place', ...place.location, name: place.name, selected: true }]);
          moveCamera({ center: [place.location.lon, place.location.lat], zoom: Math.max(16, mapRef.current?.getZoom() ?? 0) });
        })
        .catch(fail);
    } else if (params.group) {
      const group = params.group;
      const from =
        params.lat !== null && params.lon !== null
          ? { lat: params.lat, lon: params.lon, near: params.near || 'here' }
          : origin();
      setPanel({ kind: 'loading', label: `Finding the nearest ${GROUPS[group].title.toLowerCase()}…` });
      api
        .nearest({ lat: from.lat, lon: from.lon, group, limit: 20 }, signal)
        .then((result) => {
          setPanel({ kind: 'nearest', group, near: from.near, result });
          setPins(result.results.map((p) => ({ id: p.id, kind: 'place', ...p.location, name: p.name })));
          const points = result.results.map((p) => p.location).concat([{ lat: from.lat, lon: from.lon }]);
          if (result.results.length) moveCamera({ bounds: boundsOf(points) });
        })
        .catch(fail);
    } else if (params.q) {
      if (searchInfo && !searchInfo.available) {
        setPanel({ kind: 'error', error: new Error(reasonText(searchInfo.reason)) });
        return;
      }
      setPanel({ kind: 'loading', label: 'Searching…' });
      const near = mapCenter();
      api
        .search({ q: params.q, groups: ['places', 'addresses', 'divisions'], limit: 10, ...near }, signal)
        .then((result) => {
          setPanel({ kind: 'search', q: params.q, groups: result.groups });
          const pins: Pin[] = [];
          for (const group of result.groups) {
            if (group.group === 'places') {
              for (const p of group.results) pins.push({ id: p.id, kind: 'place', ...p.location, name: p.name });
            } else if (group.group === 'addresses') {
              for (const a of group.results) pins.push({ id: a.id, kind: 'address', ...a.location, name: a.label });
            }
          }
          setPins(pins);
          if (pins.length) moveCamera({ bounds: boundsOf(pins) });
        })
        .catch(fail);
    } else if (params.lat !== null && params.lon !== null) {
      const { lat, lon } = params;
      const label = params.label || null;
      setPanel({ kind: 'point', lat, lon, label, reverse: null });
      setPins([{ id: 'point', kind: 'point', lat, lon, name: label ?? '', selected: true }]);
      moveCamera({ center: [lon, lat], zoom: params.zoom ?? 16 });
      api
        .reverse({ lat, lon }, signal)
        .then((reverse) => setPanel({ kind: 'point', lat, lon, label, reverse }))
        .catch((error) => {
          if (!isAbort(error)) setPanel({ kind: 'point', lat, lon, label, reverse: null, error });
        });
    } else if (params.bbox) {
      setPanel({ kind: 'area', label: params.label || 'Selected area', bbox: params.bbox });
      setPins([]);
      moveCamera({ bounds: params.bbox });
    } else {
      setPanel({ kind: 'idle' });
      setPins([]);
    }
    return () => controller.abort();
  }, [data, params]);

  // Keep the user's position on the map when it changes.
  useEffect(() => {
    setPins(pinsRef.current.filter((p) => p.kind !== 'me'));
  }, [me]);

  useEffect(() => {
    if (mapReady && mapRef.current) addOverlay(mapRef.current, pinsRef.current, darkRef.current);
  }, [mapReady]);

  function chooseStyle(id: string) {
    setStyleMenu(false);
    if (id === styleId) return;
    try {
      localStorage.setItem(STYLE_KEY, id);
    } catch {
      /* private browsing */
    }
    setStyleId(id);
  }

  function locate() {
    if (!window.isSecureContext || !('geolocation' in navigator)) {
      flash(
        'Your browser only shares your location over a secure connection. Long-press the map where you are instead.',
        8000,
      );
      return;
    }
    flash('Finding your location…', 15000);
    navigator.geolocation.getCurrentPosition(
      (pos) => {
        const next = { lat: pos.coords.latitude, lon: pos.coords.longitude };
        setMe(next);
        setNotice(null);
        moveCamera({ center: [next.lon, next.lat], zoom: Math.max(15, mapRef.current?.getZoom() ?? 0) });
      },
      () => flash("Couldn't get your location. Long-press the map where you are instead.", 8000),
      { enableHighAccuracy: true, timeout: 15000, maximumAge: 60000 },
    );
  }

  function findNearest(group: EmergencyGroup) {
    const from = origin();
    go({ group, lat: from.lat.toFixed(5), lon: from.lon.toFixed(5), near: from.near });
  }

  if (info.error) {
    return (
      <div class="maps-message">
        <h1>Maps</h1>
        {isApiError(info.error, 'section_unavailable') ? (
          <Unavailable reason={info.error.problem.reason} title="Maps aren't available" />
        ) : (
          <ErrorView error={info.error} retry={info.reload} />
        )}
      </div>
    );
  }
  if (data && !data.available) {
    return (
      <div class="maps-message">
        <h1>Maps</h1>
        <Unavailable reason={data.reason} title="Maps aren't available">
          <p>
            Choose a region and the world overview in the Snug Harbor app on the Mac, then restock to bring the maps
            here.
          </p>
        </Unavailable>
      </div>
    );
  }

  const activeGroup = panel.kind === 'nearest' ? panel.group : params.group;
  const searchDisabled = Boolean(searchInfo && !searchInfo.available);
  const hasBody = panel.kind !== 'idle';

  return (
    <div class="maps" data-ready={String(mapReady)}>
      <div class="map-canvas" ref={canvasRef} role="region" aria-label="Map" />
      {!data && (
        <div class="map-notice">
          <Loading label="Loading maps…" />
        </div>
      )}

      <section class="map-panel" ref={panelRef} data-collapsed={String(collapsed && hasBody)} aria-label="Map search">
        <div class="map-panel-head">
          <h1 class="visually-hidden">Maps</h1>
          <form
            class="search-row"
            role="search"
            onSubmit={(e) => {
              e.preventDefault();
              const text = q.trim();
              if (text) go({ q: text });
            }}
          >
            <label class="search-field">
              <span class="visually-hidden">Search places, addresses and areas</span>
              <Icon name="search" size={18} />
              <input
                type="search"
                value={q}
                placeholder={searchDisabled ? 'Map search is not stocked' : 'Search places and addresses'}
                disabled={searchDisabled}
                enterKeyHint="search"
                autocomplete="off"
                onInput={(e) => setQ(e.currentTarget.value)}
              />
            </label>
            {hasBody && (
              <button type="button" class="icon-button" aria-label="Clear" onClick={() => go({})}>
                <Icon name="close" />
              </button>
            )}
            {hasBody && (
              <button
                type="button"
                class="icon-button map-panel-toggle"
                aria-expanded={!collapsed}
                aria-label={collapsed ? 'Show results' : 'Hide results'}
                onClick={() => setCollapsed((c) => !c)}
              >
                <Icon name="chevronDown" class={collapsed ? 'icon-flip' : ''} />
              </button>
            )}
          </form>
          {searchDisabled && <p class="muted small">{reasonText(searchInfo?.reason)}</p>}
          <div class="chips" role="group" aria-label="Find the nearest">
            {GROUP_ORDER.map((group) => (
              <button
                key={group}
                type="button"
                class="chip"
                aria-pressed={activeGroup === group}
                disabled={searchDisabled}
                onClick={() => findNearest(group)}
              >
                <GroupIcon group={group} size={18} />
                {GROUPS[group].title}
              </button>
            ))}
          </div>
        </div>
        <div class="map-panel-body" aria-live="polite">
          {hasBody && (
            <PanelBody
              panel={panel}
              back={backRef.current}
              onPlace={(p) => go({ place: p.id }, true)}
              onAddress={(a) => go({ lat: a.location.lat, lon: a.location.lon, label: a.label, zoom: 18 }, true)}
              onDivision={(d) => go({ bbox: d.bbox.join(','), label: d.name }, true)}
            />
          )}
        </div>
      </section>

      <div class="map-controls">
        <div class="control-group">
          <button type="button" class="icon-button" aria-label="Zoom in" onClick={() => mapRef.current?.zoomIn()}>
            <Icon name="plus" />
          </button>
          <button type="button" class="icon-button" aria-label="Zoom out" onClick={() => mapRef.current?.zoomOut()}>
            <Icon name="minus" />
          </button>
        </div>
        <div class="control-group">
          <button type="button" class="icon-button" aria-label="Show my location" aria-pressed={Boolean(me)} onClick={locate}>
            <Icon name="locate" />
          </button>
        </div>
        {data && data.styles.length > 1 && (
          <div class="control-group control-relative">
            <button
              type="button"
              class="icon-button"
              aria-label="Map style"
              aria-expanded={styleMenu}
              aria-controls="map-style-menu"
              onClick={() => setStyleMenu((open) => !open)}
            >
              <Icon name="layers" />
            </button>
          </div>
        )}
        {styleMenu && data && (
          <fieldset class="style-menu" id="map-style-menu">
            <legend class="visually-hidden">Map style</legend>
            {data.styles.map((s) => (
              <label key={s.id}>
                <input type="radio" name="map-style" checked={s.id === styleId} onChange={() => chooseStyle(s.id)} />
                {s.title}
              </label>
            ))}
          </fieldset>
        )}
      </div>

      {(notice || coverageNote || styleError) && (
        <div class="map-notice" role="status">
          {styleError ? `The map style couldn't load: ${errorText(styleError)}` : (notice ?? coverageNote)}
        </div>
      )}

      {data && data.attribution.length > 0 && (
        <details class="map-attribution">
          <summary>
            <span class="map-credit">{mapCredits(data.attribution).join(' · ')}</span>
            <span class="map-credit-more">Sources</span>
          </summary>
          <ul>
            {data.attribution.map((line) => (
              <li key={line}>{line}</li>
            ))}
          </ul>
          <a href="#/sources">All sources and licences</a>
        </details>
      )}
    </div>
  );
}

function boundsOf(points: { lat: number; lon: number }[]): BBox {
  let [w, s, e, n] = [Infinity, Infinity, -Infinity, -Infinity];
  for (const p of points) {
    w = Math.min(w, p.lon);
    e = Math.max(e, p.lon);
    s = Math.min(s, p.lat);
    n = Math.max(n, p.lat);
  }
  return [w, s, e, n];
}

function initialCamera(params: MapParams, info: MapsInfo): Camera {
  if (params.lat !== null && params.lon !== null) return { center: [params.lon, params.lat], zoom: params.zoom ?? 16 };
  if (params.bbox) return { bounds: params.bbox };
  return { center: [info.view.center.lon, info.view.center.lat], zoom: info.view.zoom };
}

interface PanelBodyProps {
  panel: Panel;
  back: Params | null;
  onPlace: (place: PlaceSummary) => void;
  onAddress: (address: Address) => void;
  onDivision: (division: Division) => void;
}

function BackButton({ back }: { back: Params | null }) {
  if (!back || !Object.keys(back).length) return null;
  return (
    <button type="button" class="button button-secondary button-small" onClick={() => navigate('/maps', back)}>
      <Icon name="back" size={16} /> Back to results
    </button>
  );
}

function PanelBody({ panel, back, onPlace, onAddress, onDivision }: PanelBodyProps) {
  switch (panel.kind) {
    case 'idle':
      return null;
    case 'loading':
      return <Loading label={panel.label} />;
    case 'error':
      return <ErrorView error={panel.error} />;
    case 'search':
      return <SearchResults panel={panel} onPlace={onPlace} onAddress={onAddress} onDivision={onDivision} />;
    case 'nearest': {
      const { result, group, near } = panel;
      const groupTitle = GROUPS[group].title.toLowerCase();
      return (
        <div class="result-group">
          <h2 class="section-sub">
            Nearest {groupTitle} to {near}
          </h2>
          {!result.in_coverage && (
            <p class="section-note">
              This spot is outside the stocked map regions, so nearby places may be missing.
            </p>
          )}
          {result.results.length ? (
            <ul class="list">
              {result.results.map((place) => (
                <li key={place.id}>
                  <PlaceItem place={place} onSelect={onPlace} />
                </li>
              ))}
            </ul>
          ) : (
            <Empty>
              No {groupTitle} found within {formatDistance(result.radius_m)}.
            </Empty>
          )}
        </div>
      );
    }
    case 'place':
      return <PlaceDetail place={panel.place} back={back} />;
    case 'point':
      return <PointDetail panel={panel} back={back} />;
    case 'area':
      return (
        <div class="place-detail">
          <h2>{panel.label}</h2>
          <p class="muted small">Pick a category above to find the nearest from the middle of this area.</p>
        </div>
      );
  }
}

function SearchResults({
  panel,
  onPlace,
  onAddress,
  onDivision,
}: {
  panel: Extract<Panel, { kind: 'search' }>;
  onPlace: (place: PlaceSummary) => void;
  onAddress: (address: Address) => void;
  onDivision: (division: Division) => void;
}) {
  const groups = panel.groups.filter((g) => g.group !== 'library' && g.group !== 'documents');
  const found = groups.some((g) => g.results.length);
  return (
    <>
      {!found && <Empty>Nothing on the map matches “{panel.q}”.</Empty>}
      {groups.map((group) => {
        const heading = group.group === 'places' ? 'Places' : group.group === 'addresses' ? 'Addresses' : 'Areas';
        if (!group.available) {
          return (
            <div class="result-group" key={group.group}>
              <h3>{heading}</h3>
              <p class="section-note">{reasonText(group.reason)}</p>
            </div>
          );
        }
        if (!group.results.length) return null;
        return (
          <div class="result-group" key={group.group}>
            <h3>{heading}</h3>
            <ul class="list">
              {group.group === 'places' &&
                group.results.map((place) => (
                  <li key={place.id}>
                    <PlaceItem place={place} onSelect={onPlace} />
                  </li>
                ))}
              {group.group === 'addresses' &&
                group.results.map((address) => (
                  <li key={address.id}>
                    <AddressItem address={address} onSelect={onAddress} />
                  </li>
                ))}
              {group.group === 'divisions' &&
                group.results.map((division) => (
                  <li key={division.id}>
                    <DivisionItem division={division} onSelect={onDivision} />
                  </li>
                ))}
            </ul>
          </div>
        );
      })}
    </>
  );
}

function PlaceDetail({ place, back }: { place: Place; back: Params | null }) {
  const datasets = [...new Set(place.sources.map((s) => s.dataset))];
  const category = place.category_title ?? humanize(place.categories.primary ?? place.category);
  return (
    <article class="place-detail">
      <BackButton back={back} />
      <h2>{place.name}</h2>
      <p class="list-meta">
        {place.group && <GroupIcon group={place.group} size={18} />} {category}
      </p>
      {place.address_line && <p>{place.address_line}</p>}
      <dl>
        {place.distance_m != null && (
          <>
            <dt>Distance</dt>
            <dd>
              <Distance meters={place.distance_m} bearing={place.bearing_deg} />
            </dd>
          </>
        )}
        {place.phones.length > 0 && (
          <>
            <dt>Phone</dt>
            <dd>
              {place.phones.map((phone, i) => (
                <span key={phone}>
                  {i > 0 && ', '}
                  <a href={`tel:${phone.replace(/[^\d+]/g, '')}`}>{phone}</a>
                </span>
              ))}
            </dd>
          </>
        )}
        {place.websites.length > 0 && (
          <>
            <dt>Website</dt>
            <dd>
              {place.websites.join(', ')}
              <span class="muted small"> (on the internet)</span>
            </dd>
          </>
        )}
        {place.emails && place.emails.length > 0 && (
          <>
            <dt>Email</dt>
            <dd>{place.emails.join(', ')}</dd>
          </>
        )}
        {place.categories.alternate.length > 0 && (
          <>
            <dt>Also</dt>
            <dd>{place.categories.alternate.map(humanize).join(', ')}</dd>
          </>
        )}
        <dt>Location</dt>
        <dd>{formatCoords(place.location.lat, place.location.lon)}</dd>
        <dt>Data</dt>
        <dd>
          Overture {place.release}
          {datasets.length > 0 && ` · from ${datasets.join(', ')}`}
        </dd>
      </dl>
      <p class="muted small">Opening hours and details may have changed since the last restock.</p>
    </article>
  );
}

function PointDetail({ panel, back }: { panel: Extract<Panel, { kind: 'point' }>; back: Params | null }) {
  const { reverse } = panel;
  const title = panel.label ?? reverse?.address?.label ?? 'Dropped pin';
  const areas = reverse?.divisions ?? [];
  return (
    <article class="place-detail">
      <BackButton back={back} />
      <h2>{title}</h2>
      {!reverse && !panel.error && <Loading label="Looking up this spot…" />}
      {panel.error != null && <p class="section-note">{errorText(panel.error)}</p>}
      {reverse?.address && reverse.address.label !== title && <p>{reverse.address.label}</p>}
      <dl>
        {areas.length > 0 && (
          <>
            <dt>In</dt>
            <dd>
              {areas.map((d, i) => (
                <span key={d.id}>
                  {i > 0 && ', '}
                  {d.name}
                  <span class="muted small"> ({divisionKind(d.subtype)})</span>
                </span>
              ))}
            </dd>
          </>
        )}
        {reverse?.address?.distance_m != null && (
          <>
            <dt>Nearest address</dt>
            <dd>
              {formatDistance(reverse.address.distance_m)} away
            </dd>
          </>
        )}
        <dt>Location</dt>
        <dd>{formatCoords(panel.lat, panel.lon)}</dd>
      </dl>
      {reverse && !reverse.in_coverage && (
        <p class="section-note">This spot is outside the stocked map regions, so addresses here aren't searchable.</p>
      )}
      <p class="muted small">Pick a category above to find the nearest from here.</p>
    </article>
  );
}
