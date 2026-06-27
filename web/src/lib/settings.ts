// Local, client-side preferences (single-user app — no server round-trip needed).

const LOAD_IMAGES = "nexus.loadRemoteImages";

// Remote images in emails are OFF by default: they can track when a message is
// opened. The Settings tab toggles this.
export function getLoadImages(): boolean {
  return localStorage.getItem(LOAD_IMAGES) === "1";
}

export function setLoadImages(on: boolean): void {
  localStorage.setItem(LOAD_IMAGES, on ? "1" : "0");
}
