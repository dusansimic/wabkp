/**
 * A server stream that a test controls. Hand `iterate()` to the fake service
 * and call `push`, `end` or `fail` from the test.
 */
export class Feed<T> {
  private queue: T[] = [];
  private waiting: ((r: IteratorResult<T>) => void) | undefined;
  private failure: Error | undefined;
  private done = false;
  /** Number of times the service started a stream. */
  opened = 0;

  push(value: T) {
    if (this.waiting) {
      const w = this.waiting;
      this.waiting = undefined;
      w({ value, done: false });
    } else {
      this.queue.push(value);
    }
  }

  end() {
    this.done = true;
    this.waiting?.({ value: undefined, done: true });
  }

  fail(err: Error) {
    this.failure = err;
    this.waiting?.({ value: undefined, done: true });
  }

  async *iterate(): AsyncGenerator<T> {
    this.opened++;
    for (;;) {
      if (this.queue.length > 0) {
        yield this.queue.shift() as T;
        continue;
      }
      if (this.failure) throw this.failure;
      if (this.done) return;
      const r = await new Promise<IteratorResult<T>>((resolve) => {
        this.waiting = resolve;
      });
      if (r.done) {
        if (this.failure) throw this.failure;
        return;
      }
      yield r.value;
    }
  }
}
