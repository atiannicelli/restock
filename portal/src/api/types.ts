import type { components } from './schema';

type S = components['schemas'];

export type Problem = S['Problem'];
export type Status = S['Status'];
export type Section = S['Section'];
export type SectionId = S['SectionId'];
export type UnavailableReason = S['UnavailableReason'];
export type Freshness = S['Freshness'];
export type ServingState = S['ServingState'];
export type Category = S['Category'];
export type Licence = S['Licence'];
export type OvertureTheme = S['OvertureTheme'];
export type Location = S['Location'];
export type BBox = S['BBox'];
export type EmergencyGroup = S['EmergencyGroup'];
export type DivisionSubtype = S['DivisionSubtype'];

export type Book = S['Book'];
export type LibraryHit = S['LibraryHit'];
export type LibrarySearchResults = S['LibrarySearchResults'];
export type LibrarySuggestion = S['LibrarySuggestion'];
export type BookList = { books: Book[]; languages: { lang: string; count: number }[] };

export type UnifiedSearchResults = S['UnifiedSearchResults'];
export type SearchGroup = S['SearchGroup'];
export type SearchGroupId = S['SearchGroupId'];
export type DocumentHit = S['DocumentHit'];

export type MapsInfo = S['MapsInfo'];
export type MapStyle = S['MapStyle'];
export type MapSource = S['MapSource'];
export type MapStyleDocument = S['MapStyleDocument'];

export type PlaceSummary = S['PlaceSummary'];
export type Place = S['Place'];
export type PlaceResults = S['PlaceResults'];
export type NearestResults = S['NearestResults'];
export type PlaceCategories = S['PlaceCategories'];
export type AddressParts = S['AddressParts'];
export type Address = S['Address'];
export type AddressResults = S['AddressResults'];
export type Division = S['Division'];
export type DivisionResults = S['DivisionResults'];
export type ReverseResult = S['ReverseResult'];

export type ToolName = S['ToolName'];
export type AskInfo = S['AskInfo'];
export type AskSessionSummary = S['AskSessionSummary'];
export type AskSession = S['AskSession'];
export type AskSessionList = { sessions: AskSessionSummary[]; total: number; next_offset: number | null };
export type MessageCreate = S['MessageCreate'];
export type Message = S['Message'];
export type MessageState = S['MessageState'];
export type Citation = S['Citation'];
export type ToolCall = S['ToolCall'];
export type AskEvent = S['AskEvent'];
export type AskEventType = S['AskEventType'];

export type Document = S['Document'];
export type FileList = S['FileList'];
export type FileEntry = S['FileEntry'];
export type Source = S['Source'];

export type LearnChannel = S['LearnChannel'];
export type LearnInfo = { channels: LearnChannel[] };
export type MediaLibrary = S['MediaLibrary'];
export type MediaInfo = { libraries: MediaLibrary[]; web_url: string; server_urls: string[] };
export type PhotosInfo = { server_urls: string[]; port: number };
