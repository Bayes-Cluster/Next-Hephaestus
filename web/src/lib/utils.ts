import { clsx, type ClassValue } from "clsx"
import { twMerge } from "tailwind-merge"

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

export type Tone = "default" | "warning" | "critical"

// How close a used quota or a reserved GPU is to its limit.
export function usageTone(percent: number): Tone {
  return percent >= 90 ? "critical" : percent >= 80 ? "warning" : "default"
}
