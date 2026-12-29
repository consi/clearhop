/** recall reads settings from the store of the browser. A private window can refuse it, so the usual values are the answer. */
export function recall<T extends object>(key: string, usual: T): T {
  try {
    return { ...usual, ...JSON.parse(localStorage.getItem(`clearhop.${key}`) ?? '{}') };
  } catch {
    return usual;
  }
}

export function remember(key: string, v: unknown) {
  try {
    localStorage.setItem(`clearhop.${key}`, JSON.stringify(v));
  } catch { /* the settings stay only until the page closes */ }
}
