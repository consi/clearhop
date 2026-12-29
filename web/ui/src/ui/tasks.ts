import { createStore } from 'solid-js/store';

/** Work in the background that the user can see. */
export interface Task { id: number; name: string; done: number; start: number; cancel?: () => void }

const [tasks, setTasks] = createStore<Task[]>([]);
export { tasks };
let last = 0;

/** begin shows a task. The functions change its progress (0 to 1) and remove it. */
export function begin(name: string, cancel?: () => void) {
  const id = ++last;
  setTasks(tasks.length, { id, name, done: 0, start: performance.now(), cancel });
  return {
    progress: (done: number) => setTasks((t) => t.id === id, (t) => ({ done, start: t.done < 0 ? performance.now() : t.start })), // the time of waiting does not count
    end: () => setTasks((l) => l.filter((t) => t.id !== id)),
  };
}

/** left estimates the remaining time of a task in words, when there is enough progress for it. */
export function left(t: Task): string {
  const spent = (performance.now() - t.start) / 1000;
  if (t.done < 0.03 || spent < 3) return '';
  const s = (spent * (1 - t.done)) / t.done;
  return s < 60 ? `${Math.max(1, Math.round(s / 5) * 5)} s left` : `${Math.round(s / 60)} min left`;
}
