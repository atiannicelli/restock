import type { ExpressionSpecification } from '@maplibre/maplibre-gl-style-spec';
import type { EmergencyGroup } from '../api/types';

export interface GroupInfo {
  title: string;
  /** Maki icon name. */
  icon: string;
  color: string;
  /** Overture categories drawn with this group's icon on the map. */
  categories: string[];
}

export const GROUPS: Record<EmergencyGroup, GroupInfo> = {
  hospital: {
    title: 'Hospitals',
    icon: 'hospital',
    color: '#c62828',
    categories: ['hospital', 'childrens_hospital', 'general_hospital'],
  },
  urgent_care: {
    title: 'Urgent care',
    icon: 'doctor',
    color: '#d84315',
    categories: ['urgent_care_clinic', 'emergency_room', 'urgent_care'],
  },
  pharmacy: { title: 'Pharmacies', icon: 'pharmacy', color: '#2e7d32', categories: ['pharmacy', 'drugstore'] },
  doctor: {
    title: 'Doctors',
    icon: 'doctor',
    color: '#ad1457',
    categories: ['doctor', 'family_practice', 'medical_center', 'community_health_center', 'walk_in_clinic'],
  },
  shelter: {
    title: 'Shelters',
    icon: 'shelter',
    color: '#6a1b9a',
    categories: ['homeless_shelter', 'emergency_shelter', 'shelter'],
  },
  police: { title: 'Police', icon: 'police', color: '#1565c0', categories: ['police_department', 'police_station'] },
  fire_station: {
    title: 'Fire stations',
    icon: 'fire-station',
    color: '#e65100',
    categories: ['fire_department', 'fire_station'],
  },
  water: {
    title: 'Drinking water',
    icon: 'drinking-water',
    color: '#0277bd',
    categories: ['drinking_water_dispenser', 'drinking_water', 'water_supplier'],
  },
  food: {
    title: 'Food banks',
    icon: 'restaurant',
    color: '#ef6c00',
    categories: ['food_banks', 'food_bank', 'soup_kitchen', 'community_kitchen'],
  },
  grocery: {
    title: 'Groceries',
    icon: 'grocery',
    color: '#558b2f',
    categories: ['grocery_store', 'supermarket', 'convenience_store'],
  },
  fuel: { title: 'Fuel', icon: 'fuel', color: '#455a64', categories: ['gas_station', 'fuel_station'] },
  hardware: {
    title: 'Hardware',
    icon: 'hardware',
    color: '#6d4c41',
    categories: ['hardware_store', 'home_improvement_store'],
  },
  lodging: { title: 'Lodging', icon: 'lodging', color: '#4527a0', categories: ['hotel', 'motel', 'hostel'] },
  community_centre: {
    title: 'Community centres',
    icon: 'town-hall',
    color: '#00838f',
    categories: ['community_center', 'community_centre', 'town_hall', 'civic_center'],
  },
};

/** Most urgent first. Also the order of the quick-find chips on the map. */
export const GROUP_ORDER: EmergencyGroup[] = [
  'hospital',
  'urgent_care',
  'pharmacy',
  'shelter',
  'water',
  'police',
  'fire_station',
  'doctor',
  'food',
  'grocery',
  'fuel',
  'hardware',
  'lodging',
  'community_centre',
];

/**
 * The emergency group of a place feature in Overture's tiles, or `other`. Tiles carry `categories` as a JSON string
 * (and newer releases a `basic_category`), so whole quoted category names are matched inside them.
 */
export function placeGroupExpression(): ExpressionSpecification {
  const haystack: ExpressionSpecification = [
    'concat',
    '"',
    ['to-string', ['coalesce', ['get', 'basic_category'], '']],
    '"',
    ['to-string', ['coalesce', ['get', 'categories'], '']],
  ];
  const branches: unknown[] = [];
  for (const group of GROUP_ORDER) {
    branches.push(['any', ...GROUPS[group].categories.map((c) => ['in', `"${c}"`, haystack])], group);
  }
  return ['case', ...branches, 'other'] as ExpressionSpecification;
}

export function groupTitle(group: EmergencyGroup | null | undefined): string {
  return group ? GROUPS[group].title : '';
}
