import { View, div, image, svg } from "gpui-kit";
import { h_flex, v_flex } from "gpui-base";
import { checking, exec, home, layout, panes, run, spaces, terminals, theme, watchFolder, window } from "herdr";

const SIDEBAR_ID = "sidebar";
const DEFAULT_SIDEBAR_WIDTH = 268;
const RANK = { blocked: 4, done: 3, working: 2, idle: 1 };
const urgency = (s) => RANK[s] ?? 0;

function findNode(node, id) {
  if (node?.id === id) return node;
  for (const child of node?.children ?? []) {
    const found = findNode(child, id);
    if (found) return found;
  }
  return null;
}

function normalizePath(p) {
  return (p ?? "").replace(/\/+$/, "");
}

function appIcon(program, size, t) {
  if (!program?.icon) return null;
  return program.tint
    ? svg(program.icon).size(size).flex_none().text_color(t.foreground)
    : image(program.icon).size(size).flex_none();
}

function statusMark(t, status) {
  if (status === "blocked") {
    return h_flex().h(18).px(5).flex_none().items_center().justify_center().rounded(5)
      .bg(t.blocked + "26").text_color(t.blocked).text_size(10.5).font_semibold().child("Needs you");
  }
  const slot = h_flex().w(14).flex_none().items_center().justify_center();
  if (status === "working") {
    return slot.child(svg("mods/workspace-chrome/spinner.svg").size(12).text_color(t.working).spin(900));
  }
  const dot = div().size(7).rounded_full();
  if (status === "idle") return slot.child(dot.border(1.5).border_color(t.idle ?? t.dim));
  if (status === "done") return slot.child(dot.bg(t.done));
  return slot;
}

function readFolded() {
  try {
    const raw = JSON.parse(localStorage.getItem("first-mates.folded") ?? "{}");
    return raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  } catch {
    return {};
  }
}

export default class FirstMatesView extends View {
  init(_props, cx) {
    this.projects = [];
    this.projectsDir = `${home()}/Work/projects`;
    this.loading = false;
    this.opening = new Set();
    this.folded = readFolded();
    this.watch = null;
    this.closed = false;

    if (checking()) return;
    this.reload(cx);
    this.startWatch(cx);
    cx.timer.every(30000, (cx) => {
      if (window()?.visible) this.reload(cx);
    });
  }

  close() {
    this.closed = true;
    this.watch?.cancel();
    this.watch = null;
  }

  saveFolded() {
    if (!checking()) {
      localStorage.setItem("first-mates.folded", JSON.stringify(this.folded));
    }
  }

  toggleProject(slug, cx) {
    this.folded[slug] = !this.folded[slug];
    this.saveFolded();
    cx.notify();
  }

  async reload(cx) {
    if (this.loading || this.closed) return;
    this.loading = true;
    try {
      const res = await exec("fm", ["projects", "--json"]);
      if (res.code === 0 && res.stdout.trim()) {
        const data = JSON.parse(res.stdout);
        this.projects = Array.isArray(data.projects) ? data.projects : [];
        if (data.projects_dir) this.projectsDir = data.projects_dir;
      }
    } catch {
      // Keep last known project list on transient failure.
    } finally {
      this.loading = false;
      if (!this.closed) cx.notify();
    }
  }

  startWatch(cx) {
    cx.spawn(async (cx) => {
      while (!this.closed) {
        try {
          const watch = watchFolder(this.projectsDir);
          this.watch = watch;
          const changed = await watch;
          if (this.closed || !changed.length) break;
          await this.reload(cx);
        } catch {
          break;
        }
      }
    });
  }

  openOrFocusProject(project, space, controller, cx) {
    if (space) {
      run("space.select", { id: space.id });
      if (controller) run("pane.focus", { terminal: controller.address });
      return;
    }
    if (this.opening.has(project.slug)) return;
    this.opening.add(project.slug);
    cx.notify();
    cx.spawn(async (cx) => {
      try {
        await exec("fm", ["open", project.slug]);
      } finally {
        this.opening.delete(project.slug);
        if (!this.closed) cx.notify();
      }
    });
  }

  focusRepo(repo, allSpaces) {
    const repoRoot = normalizePath(repo.path);
    const localSpaces = allSpaces.filter((s) => !s.machine && s.folder);
    const exactMain = localSpaces.find((s) => {
      const f = normalizePath(s.folder);
      return f === `${repoRoot}/main` || f === `${repoRoot}/master`;
    });
    const anyWorktree = exactMain ?? localSpaces.find((s) => {
      const f = normalizePath(s.folder);
      return f === repoRoot || f.startsWith(`${repoRoot}/`);
    });
    if (anyWorktree) {
      run("space.select", { id: anyWorktree.id });
    } else {
      run("space.new", { name: repo.name, folder: `${repoRoot}/main` });
    }
  }

  focusWorker(worker, paneByTerminal) {
    if (paneByTerminal.has(worker.address)) {
      run("pane.focus", { terminal: worker.address });
    } else {
      run("terminal.peek", { terminal: worker.address });
    }
  }

  narrowRail(t, allSpaces, liveTerminals) {
    return v_flex().size_full().min_h(0).items_center().py(4).gap(3)
      .children(this.projects.map((p) => {
        const dir = normalizePath(p.dir);
        const space = allSpaces.find((s) => !s.machine && normalizePath(s.folder) === dir);
        const controller = liveTerminals.find((x) => x.labels?.project === p.name && x.labels?.role === "first-mate");
        const active = Boolean(space?.active);
        const status = controller?.status ?? null;
        return h_flex().id(`fm-rail-${p.slug}`).relative().w(32).h(26).rounded(6).flex_none()
          .items_center().justify_center().cursor_pointer()
          .when(active, (el) => el.bg(t.selected))
          .when(!active, (el) => el.hover((s) => s.bg(t.hover)))
          .tooltip(`First Mate: ${p.name}`)
          .on_click((_e, cx) => this.openOrFocusProject(p, space, controller, cx))
          .child(svg("mods/workspace-chrome/layers.svg").size(14).text_color(active ? t.accent : t.muted))
          .when(Boolean(status), (el) => el.child(
            div().absolute().right(3).bottom(3).size(6).rounded_full().bg(t[status] ?? t.dim)
          ));
      }));
  }

  renderProject(project, t, allSpaces, liveTerminals, paneByTerminal) {
    const slug = project.slug;
    const name = project.name;
    const dir = normalizePath(project.dir);
    const space = allSpaces.find((s) => !s.machine && normalizePath(s.folder) === dir);
    const active = Boolean(space?.active);
    const folded = Boolean(this.folded[slug]);

    const projectTerms = liveTerminals.filter((x) => x.labels?.project === name);
    const controller = projectTerms.find((x) => x.labels?.role === "first-mate") ?? null;
    const workers = projectTerms.filter((x) => x.labels?.role === "worker");

    let topStatus = controller?.status ?? null;
    for (const w of workers) {
      if (urgency(w.status) > urgency(topStatus)) topStatus = w.status;
    }

    const isOpening = this.opening.has(slug);
    const rows = [];

    rows.push(
      h_flex().id(`fm-proj-${slug}`).h(30).px(8).gap(6).rounded(7).flex_none().items_center()
        .when(active, (el) => el.bg(t.selected))
        .when(!active, (el) => el.hover((s) => s.bg(t.hover)))
        .cursor_pointer()
        .tooltip(`${name} (${project.dir})`)
        .on_click((_e, cx) => this.openOrFocusProject(project, space, controller, cx))
        .child(
          h_flex().id(`fm-fold-${slug}`).size(18).flex_none().items_center().justify_center().rounded(4)
            .text_color(t.dim).hover((s) => s.bg(t.hover).text_color(t.foreground))
            .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
            .on_click((_e, cx) => {
              cx.stop_propagation();
              this.toggleProject(slug, cx);
            })
            .child(svg(`mods/workspace-chrome/chevron-${folded ? "right" : "down"}.svg`).size(11))
        )
        .child(
          controller?.program
            ? appIcon(controller.program, 14, t)
            : svg("mods/workspace-chrome/layers.svg").size(14).flex_none().text_color(active ? t.accent : t.dim)
        )
        .child(
          div().flex_1().min_w(0).truncate()
            .text_color(active || controller ? t.foreground : t.muted)
            .font_medium()
            .child(name)
        )
        .when(isOpening, (el) => el.child(
          svg("mods/workspace-chrome/spinner.svg").size(12).text_color(t.working).spin(900)
        ))
        .when(!isOpening && Boolean(topStatus), (el) => el.child(statusMark(t, topStatus)))
        .when(!isOpening && !topStatus && !space, (el) => el.child(
          div().flex_none().text_size(11).text_color(t.dim).child("open")
        ))
    );

    if (!folded) {
      for (const repo of project.repos ?? []) {
        const repoWorkers = workers.filter((w) => w.labels?.repo === repo.name);
        const repoRoot = normalizePath(repo.path);
        const repoActive = allSpaces.some((s) => s.active && !s.machine && normalizePath(s.folder).startsWith(`${repoRoot}/`));

        rows.push(
          h_flex().id(`fm-repo-${slug}-${repo.name}`).h(25).pl(26).pr(8).gap(7).rounded(6).flex_none().items_center()
            .when(repoActive, (el) => el.bg(t.selected))
            .when(!repoActive, (el) => el.hover((s) => s.bg(t.hover)))
            .cursor_pointer()
            .tooltip(`${repo.name} → ${repo.path}`)
            .on_click(() => this.focusRepo(repo, allSpaces))
            .child(svg("mods/workspace-chrome/branch.svg").size(12).flex_none().text_color(t.dim))
            .child(div().flex_1().min_w(0).truncate().text_size(12.5).text_color(repoActive ? t.foreground : t.muted).child(repo.name))
            .when(repoWorkers.length > 0, (el) => el.child(
              div().flex_none().text_size(11).text_color(t.dim).child(String(repoWorkers.length))
            ))
        );

        for (const w of repoWorkers) {
          const pic = appIcon(w.program, 13, t);
          const label = w.labels?.worktree || w.name || w.address;
          const agentDesc = w.labels?.agent || w.program?.name || "worker";
          const workerMeta = w.labels?.model ? `${agentDesc} · ${w.labels.model}` : agentDesc;
          rows.push(
            h_flex().id(`fm-worker-${slug}-${w.address}`).h(24).pl(42).pr(8).gap(6).rounded(6).flex_none().items_center()
              .hover((s) => s.bg(t.hover)).cursor_pointer()
              .tooltip(`${w.name || w.address} (${workerMeta})`)
              .on_click(() => this.focusWorker(w, paneByTerminal))
              .when(Boolean(pic), (el) => el.child(pic))
              .child(div().flex_1().min_w(0).truncate().text_size(12).text_color(t.muted).child(label))
              .child(statusMark(t, w.status))
          );
        }
      }
    }

    return rows;
  }

  render() {
    const t = theme();
    const root = layout();
    const sidebar = findNode(root, SIDEBAR_ID);
    const width = sidebar?.size?.px ?? DEFAULT_SIDEBAR_WIDTH;
    const narrow = typeof width === "number" && width < 160;

    const allSpaces = spaces();
    const liveTerminals = terminals().filter((x) => x.state === "live");
    const paneByTerminal = new Map(panes().filter((p) => p.terminal).map((p) => [p.terminal, p]));

    if (narrow) {
      return this.narrowRail(t, allSpaces, liveTerminals);
    }

    const rows = [];
    for (const project of this.projects) {
      rows.push(...this.renderProject(project, t, allSpaces, liveTerminals, paneByTerminal));
    }

    return v_flex().size_full().min_h(0).text_size(13)
      .child(
        h_flex().h(30).flex_none().mx(8).px(8).mt(1).items_center().justify_between()
          .text_size(11.5).font_medium().text_color(t.dim)
          .child(
            h_flex().gap(6).items_center()
              .child("First Mates")
              .when(this.projects.length > 0, (el) => el.child(
                div().text_color(t.dim).opacity(0.8).child(String(this.projects.length))
              ))
          )
      )
      .when(this.projects.length === 0, (el) => el.child(
        div().px(16).text_size(12).line_height("18px").text_color(t.dim)
          .child("Run `fm init <project> <repos...>` to add a project.")
      ))
      .child(
        v_flex().id("first-mates-list").flex_1().min_h(0).px(8)
          .overflow_y_scrollbar().mode("hover")
          .children(rows)
      );
  }
}
