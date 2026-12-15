export interface Hit {
  url: string;
  line: number;
  context: string;
}

export interface Problem extends Hit {
  file: string;
}

export const ALLOWED: Map<string, string>;
export const LICENCE_COMMENT: RegExp;
export const SKIPPED: Map<string, string>;
export function scanText(text: string): Hit[];
export function checkOffline(dir: string): Promise<{ files: number; problems: Problem[] }>;
