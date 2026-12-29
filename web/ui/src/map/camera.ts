/** Camera has the centre of the view in EPSG:2180 and the scale. The target runs ahead, and the camera follows it smoothly. */
export class Camera {
  e = 500000;
  n = 500000;
  /** metres for each CSS pixel */
  scale = 1200;
  width = 1;
  height = 1;

  private goal = 1200;
  private hold: { x: number; y: number; e: number; n: number } | undefined; // the place under the pointer during a zoom
  private vx = 0; // CSS pixels for each ms
  private vy = 0;
  private flight: { t: number; time: number; from: [number, number, number]; to: [number, number, number] } | undefined;
  private calm = matchMedia('(prefers-reduced-motion: reduce)');

  static MIN = 0.12;
  static MAX = 2600;

  toMap(x: number, y: number): [number, number] {
    return [this.e + (x - this.width / 2) * this.scale, this.n - (y - this.height / 2) * this.scale];
  }
  toScreen(e: number, n: number): [number, number] {
    return [(e - this.e) / this.scale + this.width / 2, (this.n - n) / this.scale + this.height / 2];
  }

  pan(dx: number, dy: number) {
    this.flight = undefined;
    this.hold = undefined;
    this.goal = this.scale;
    this.vx = this.vy = 0;
    this.e -= dx * this.scale;
    this.n += dy * this.scale;
    this.limit();
  }
  throw(vx: number, vy: number) {
    if (this.calm.matches || Math.hypot(vx, vy) < 0.08) return;
    const k = Math.min(1, 3.5 / Math.hypot(vx, vy)); // a jerk must not throw the map out of sight
    this.vx = vx * k;
    this.vy = vy * k;
  }
  stop() {
    this.vx = this.vy = 0;
    this.flight = undefined;
  }

  /** zoom changes the scale around a place on the screen. A factor of less than 1 goes nearer. */
  zoom(factor: number, x = this.width / 2, y = this.height / 2, now = false) {
    this.flight = undefined;
    this.vx = this.vy = 0;
    this.goal = clamp(this.goal * factor, Camera.MIN, Camera.MAX);
    const [e, n] = this.toMap(x, y);
    this.hold = { x, y, e, n };
    if (now || this.calm.matches) this.approach(this.goal);
  }

  fly(e: number, n: number, scale: number, now = false) {
    this.vx = this.vy = 0;
    this.hold = undefined;
    scale = clamp(scale, Camera.MIN, Camera.MAX);
    if (now || this.calm.matches) {
      [this.e, this.n, this.scale, this.goal] = [e, n, scale, scale];
      return;
    }
    const far = Math.hypot(e - this.e, n - this.n) / Math.max(this.scale, scale) / Math.max(this.width, this.height);
    this.flight = { t: 0, time: clamp(350 + 250 * Math.log2(1 + far) + 90 * Math.abs(Math.log2(scale / this.scale)), 350, 1600), from: [this.e, this.n, this.scale], to: [e, n, scale] };
  }

  /** step moves the camera by a time in ms. It returns false if the camera does not move any more. */
  step(dt: number): boolean {
    dt = Math.min(dt, 50);
    const f = this.flight;
    if (f) {
      f.t += dt;
      const t = Math.min(1, f.t / f.time), s = t * t * (3 - 2 * t);
      const [e0, n0, s0] = f.from, [e1, n1, s1] = f.to;
      const far = Math.hypot(e1 - e0, n1 - n0) / Math.max(this.width, this.height);
      const top = Math.max(s0, s1, far * 0.7); // go up on the way, if the target is not on the screen
      const up = Math.log(top) - (Math.log(s0) * (1 - s) + Math.log(s1) * s);
      this.scale = this.goal = Math.exp(Math.log(s0) * (1 - s) + Math.log(s1) * s + Math.max(0, up) * Math.sin(Math.PI * s) ** 2);
      this.e = e0 + (e1 - e0) * s;
      this.n = n0 + (n1 - n0) * s;
      if (t >= 1) {
        this.flight = undefined;
        [this.e, this.n, this.scale] = f.to;
        this.goal = this.scale;
      }
      return true;
    }
    let moves = false;
    if (this.scale !== this.goal) {
      const next = this.goal * Math.exp(Math.log(this.scale / this.goal) * Math.exp(-dt / 70));
      this.approach(Math.abs(Math.log(next / this.goal)) < 0.0015 ? this.goal : next);
      moves = true;
    }
    if (this.vx || this.vy) {
      this.e -= this.vx * dt * this.scale;
      this.n += this.vy * dt * this.scale;
      const k = Math.exp(-dt / 260);
      this.vx *= k;
      this.vy *= k;
      if (Math.hypot(this.vx, this.vy) < 0.01) this.vx = this.vy = 0;
      this.limit();
      moves = true;
    }
    return moves;
  }

  private approach(scale: number) {
    this.scale = scale;
    const h = this.hold;
    if (h) {
      this.e = h.e - (h.x - this.width / 2) * scale;
      this.n = h.n + (h.y - this.height / 2) * scale;
    }
    this.limit();
  }
  private limit() {
    this.e = clamp(this.e, 100000, 950000);
    this.n = clamp(this.n, 80000, 860000);
  }
}

export const clamp = (v: number, a: number, b: number) => Math.min(b, Math.max(a, v));
