import { useCallback, useEffect, useState } from "react";
import { addFact, deleteFact, editFact, listFacts, type Fact } from "../lib/api";

// AdvisorMemory lists everything the advisor remembers about the owner. Facts
// are the advisor's long-term memory: they're injected into every new session,
// so editing or deleting one here changes what it knows.
export function AdvisorMemory({ csrf }: { csrf?: string }) {
  const [facts, setFacts] = useState<Fact[]>([]);
  const [cats, setCats] = useState<string[]>([]);
  const [history, setHistory] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [editing, setEditing] = useState<number | null>(null);
  const [draft, setDraft] = useState({ category: "goal", content: "" });

  const load = useCallback(() => {
    listFacts(history)
      .then((r) => {
        setFacts(r.facts);
        setCats(r.categories);
        setErr(null);
      })
      .catch((e) => setErr(String(e.message)));
  }, [history]);
  useEffect(load, [load]);

  const run = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
      setErr(null);
      load();
      return true;
    } catch (e) {
      setErr(String((e as Error).message));
      return false;
    }
  };

  const add = async () => {
    if (!csrf || !draft.content.trim()) return;
    if (await run(() => addFact(csrf, draft.category, draft.content))) setDraft({ ...draft, content: "" });
  };

  const byCat = cats
    .map((c) => ({ cat: c, items: facts.filter((f) => f.category === c) }))
    .filter((g) => g.items.length > 0);

  return (
    <div className="adv-panel">
      <div className="adv-panel-head">
        <span>
          {facts.filter((f) => f.active).length} ACTIVE FACTS · injected into every new advisor session
        </span>
        <label className="adv-check">
          <input type="checkbox" checked={history} onChange={() => setHistory((h) => !h)} />
          SHOW HISTORY
        </label>
      </div>

      <div className="adv-form-row">
        <select className="input adv-w-cat" value={draft.category} onChange={(e) => setDraft({ ...draft, category: e.target.value })}>
          {cats.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>
        <input
          className="input"
          placeholder="Add a fact, e.g. “Wants a $10,000 emergency fund before investing more”"
          value={draft.content}
          onChange={(e) => setDraft({ ...draft, content: e.target.value })}
          onKeyDown={(e) => e.key === "Enter" && add()}
        />
        <button type="button" className="btn" onClick={add} disabled={!draft.content.trim()}>
          ADD
        </button>
      </div>
      {err && <div className="adv-err">{err}</div>}

      {byCat.length === 0 && <p className="adv-dim">Nothing remembered yet. The advisor saves facts as you talk.</p>}
      {byCat.map((g) => (
        <section key={g.cat} className="adv-group">
          <h4 className="adv-h">{g.cat.replace("_", " ").toUpperCase()}</h4>
          {g.items.map((f) =>
            editing === f.id ? (
              <FactEditor
                key={f.id}
                fact={f}
                cats={cats}
                onCancel={() => setEditing(null)}
                onSave={async (category, content) => {
                  if (csrf && (await run(() => editFact(csrf, f.id, category, content)))) setEditing(null);
                }}
              />
            ) : (
              <div key={f.id} className={f.active ? "adv-fact" : "adv-fact inactive"}>
                <div className="adv-fact-body">
                  <div>{f.content}</div>
                  <div className="adv-dim">
                    #{f.id} · {f.updatedAt.slice(0, 10)}
                    {f.sourceConversationId ? ` · from chat #${f.sourceConversationId}` : " · added by you"}
                    {f.supersededBy && ` · superseded by #${f.supersededBy}`}
                    {f.forgottenAt && ` · forgotten ${f.forgottenAt.slice(0, 10)}`}
                  </div>
                </div>
                <div className="adv-row-actions">
                  <button type="button" className="btn ghost sm" onClick={() => setEditing(f.id)}>
                    EDIT
                  </button>
                  <button
                    type="button"
                    className="btn ghost sm danger"
                    onClick={() => csrf && confirm("Delete this fact for good?") && run(() => deleteFact(csrf, f.id))}
                  >
                    DELETE
                  </button>
                </div>
              </div>
            ),
          )}
        </section>
      ))}
    </div>
  );
}

function FactEditor({
  fact,
  cats,
  onSave,
  onCancel,
}: {
  fact: Fact;
  cats: string[];
  onSave: (category: string, content: string) => void;
  onCancel: () => void;
}) {
  const [category, setCategory] = useState(fact.category);
  const [content, setContent] = useState(fact.content);
  return (
    <div className="adv-fact editing">
      <select className="input adv-w-cat" value={category} onChange={(e) => setCategory(e.target.value)}>
        {cats.map((c) => (
          <option key={c} value={c}>
            {c}
          </option>
        ))}
      </select>
      <textarea className="input" rows={2} value={content} onChange={(e) => setContent(e.target.value)} />
      <div className="adv-row-actions">
        <button type="button" className="btn sm" onClick={() => onSave(category, content)} disabled={!content.trim()}>
          SAVE
        </button>
        <button type="button" className="btn ghost sm" onClick={onCancel}>
          CANCEL
        </button>
      </div>
    </div>
  );
}
