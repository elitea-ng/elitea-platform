import React from "react";

export interface User {
  id: string;
}

export class Svc {
  run(): string {
    return "ok";
  }
}

export class ViewModel {
  pending?: Promise<User | null>;
  items: (User | Svc)[] = [];

  exec(x: unknown): string {
    const clean = `tpl`.trim();
    const ok = /^re$/.test(clean);
    return ok ? (x as Svc).run() : clean;
  }
}

export const Widget: React.FC<{ title: string }> = ({ title }) => <span>{title}</span>;
