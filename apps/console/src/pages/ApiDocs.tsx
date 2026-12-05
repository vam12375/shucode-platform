import {
  ArrowRight, BookOpen, Braces, ChevronDown, ChevronRight, CircleAlert, Clapperboard,
  Copy, KeyRound, Link2, List, PanelsTopLeft, Search, Smartphone, Terminal, X,
} from "lucide-react";
import { useRef, useState, type FormEvent } from "react";
import { navigate } from "../api.js";
import { toastErr, toastOk } from "../components/Feedback.js";
import { Glyph } from "../components/Icon.js";
import { apiDocumentation, apiOverview, type ApiEndpoint, type ApiParameter } from "./apiDocumentation.js";
import "./api-docs.css";

const DOCS_PATH = "/api-docs";
const sectionIcons = { desktop: Smartphone, gateway: Braces, media: Clapperboard, console: PanelsTopLeft };
const locations: Record<ApiParameter["location"], string> = {
  Header: "请求头",
  Path: "路径",
  Query: "查询参数",
  Body: "请求体",
};
const entries = apiDocumentation.flatMap((section) => section.endpoints.map((endpoint) => ({
  endpoint,
  section,
  search: [
    section.label, endpoint.title, endpoint.method, endpoint.path, endpoint.description, endpoint.auth,
    ...(endpoint.parameters ?? []).map((parameter) => parameter.name),
    ...(endpoint.errors ?? []).map((error) => [error.status, error.code].join(" ")),
  ].join(" ").toLowerCase(),
})));
const quickstart = entries.find(({ endpoint }) => endpoint.id === "gateway-models");

function endpointPath(id: string): string {
  return DOCS_PATH + "/" + id;
}

async function copyText(text: string, success: string) {
  try {
    await navigator.clipboard.writeText(text);
    toastOk(success);
  } catch {
    toastErr("浏览器未能写入剪贴板，请选中内容后手动复制。", "复制失败");
  }
}

function Method({ method }: { method: ApiEndpoint["method"] }) {
  return <span className="api-method" data-method={method}>{method}</span>;
}

function HighlightedCode({ text, format }: { text: string; format: "shell" | "response" }) {
  const tokens = format === "shell"
    ? /"(?:\\.|[^"\\])*"|'[^']*'|\b(?:curl|export)\b|--[\w-]+|-[a-zA-Z]\b|\$[A-Z_][A-Z_0-9]*/g
    : /"(?:\\.|[^"\\])*"|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?\b|^(?:event|data|id|retry):/gm;
  let offset = 0;
  const parts = Array.from(text.matchAll(tokens), (match) => {
    const value = match[0];
    const start = match.index;
    const prefix = text.slice(offset, start);
    offset = start + value.length;
    const quoted = value.startsWith('"') || value.startsWith("'");
    const tone = quoted
      ? format === "response" && /^\s*:/.test(text.slice(offset)) ? "key" : "string"
      : "keyword";
    return <span key={start}>{prefix}<span className={"api-token-" + tone}>{value}</span></span>;
  });
  return <code>{parts}{text.slice(offset)}</code>;
}

function Sample({ label, caption, text, format }: {
  label: string;
  caption: string;
  text: string;
  format: "shell" | "response";
}) {
  return (
    <section className="api-sample" aria-label={label}>
      <div className="api-sample-head">
        <span className="api-sample-label">
          <Glyph icon={format === "shell" ? Terminal : Braces} />
          {label}
        </span>
        <span className="api-sample-caption">{caption}</span>
        <button
          className="api-copy"
          type="button"
          aria-label={"复制" + label}
          onClick={() => void copyText(text, label + "已复制")}
        >
          <Glyph icon={Copy} size={14} />
          <span>复制</span>
        </button>
      </div>
      <pre tabIndex={0} aria-label={label + "代码"}><HighlightedCode text={text} format={format} /></pre>
    </section>
  );
}

function DocumentationOverview() {
  return (
    <div className="api-overview">
      <section className="api-overview-start" aria-labelledby="api-overview-start">
        <h2 id="api-overview-start">接入地址与认证</h2>
        <div className="api-connections">
          {apiOverview.connection.map((connection) => (
            <div className="api-connection" key={connection.title}>
              <span className="api-connection-icon"><Glyph icon={KeyRound} size={17} /></span>
              <div>
                <h3>{connection.title}</h3>
                <code>{connection.value}</code>
                <p>{connection.description}</p>
              </div>
            </div>
          ))}
        </div>
      </section>
      <section aria-labelledby="api-category-heading">
        <h2 id="api-category-heading">浏览接口</h2>
        <div className="api-categories">
          {apiDocumentation.map((section) => {
            const icon = sectionIcons[section.id as keyof typeof sectionIcons] ?? BookOpen;
            return (
              <div className="api-category" key={section.id}>
                <div className="api-category-head">
                  <span><Glyph icon={icon} size={17} /></span>
                  <h3>{section.label}</h3>
                  <small>{section.endpoints.length} 个接口</small>
                </div>
                <p>{section.description}</p>
                <ul>
                  {section.endpoints.slice(0, 2).map((endpoint) => (
                    <li key={endpoint.id}>
                      <a href={"#" + endpointPath(endpoint.id)}>
                        <Method method={endpoint.method} />
                        <span>{endpoint.title}</span>
                        <Glyph icon={ArrowRight} size={14} />
                      </a>
                    </li>
                  ))}
                </ul>
              </div>
            );
          })}
        </div>
      </section>
    </div>
  );
}

function ParameterDetails({ parameters }: { parameters: readonly ApiParameter[] }) {
  return (
    <section className="api-doc-section" aria-labelledby="api-parameters">
      <h3 id="api-parameters">请求参数</h3>
      {parameters.length ? <dl className="api-fields">
        {parameters.map((parameter) => (
          <div key={parameter.location + parameter.name}>
            <dt>
              <code>{parameter.name}</code>
              <span>{locations[parameter.location]}</span>
              <span>{parameter.type}</span>
              {parameter.required ? <span className="api-required">必填</span> : null}
            </dt>
            <dd>{parameter.description}</dd>
          </div>
        ))}
      </dl> : <p>该接口无需额外请求参数。</p>}
    </section>
  );
}

function EndpointDetails({ endpoint }: { endpoint: ApiEndpoint }) {
  const endpointUrl = new URL("#" + endpointPath(endpoint.id), window.location.href);
  return (
    <article className="api-endpoint">
      <header className="api-endpoint-head">
        <div className="api-endpoint-operation">
          <Method method={endpoint.method} />
          <code>{endpoint.path}</code>
          <button
            className="api-copy"
            type="button"
            aria-label="复制接口文档链接"
            onClick={() => void copyText(endpointUrl.href, "接口文档链接已复制")}
          >
            <Glyph icon={Link2} size={15} />
            <span>复制链接</span>
          </button>
        </div>
        <h1>{endpoint.title}</h1>
        <p>{endpoint.description}</p>
      </header>
      <div className="api-endpoint-layout">
        <div className="api-endpoint-content">
          <div className="api-auth">
            <span><Glyph icon={KeyRound} size={17} /></span>
            <div><h3>鉴权</h3><p>{endpoint.auth}</p></div>
          </div>
          <ParameterDetails parameters={endpoint.parameters ?? []} />
          {endpoint.notes?.length ? (
            <section className="api-doc-section" aria-labelledby="api-notes">
              <h3 id="api-notes">调用说明</h3>
              <ul className="api-notes">
                {endpoint.notes.map((note) => <li key={note}>{note}</li>)}
              </ul>
            </section>
          ) : null}
          {endpoint.errors?.length ? (
            <section className="api-doc-section" aria-labelledby="api-errors">
              <h3 id="api-errors">错误响应</h3>
              <dl className="api-fields">
                {endpoint.errors.map((error) => (
                  <div key={[error.status, error.code, error.description].join(":")}>
                    <dt>
                      <span className="api-status">{error.status}</span>
                      {error.code ? <code>{error.code}</code> : null}
                    </dt>
                    <dd>{error.description}</dd>
                  </div>
                ))}
              </dl>
            </section>
          ) : null}
        </div>
        <div className="api-samples">
          <Sample label="请求示例" caption="cURL" text={endpoint.request} format="shell" />
          <Sample label="响应示例" caption={endpoint.responseStatus} text={endpoint.response} format="response" />
        </div>
      </div>
    </article>
  );
}

export function ApiDocumentationPage({ endpointId }: { endpointId: string }) {
  const [query, setQuery] = useState("");
  const [indexOpen, setIndexOpen] = useState(false);
  const searchRef = useRef<HTMLInputElement>(null);
  const words = query.toLowerCase().trim().split(/\s+/u).filter(Boolean);
  const matches = entries.filter(({ search }) => words.every((word) => search.includes(word)));
  const current = entries.find(({ endpoint }) => endpoint.id === endpointId);
  const showOverview = !endpointId;
  const chooseFirstMatch = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (words.length && matches.length) {
      setIndexOpen(false);
      navigate(endpointPath(matches[0].endpoint.id));
    }
  };

  return (
    <div className="api-docs">
      {showOverview ? (
        <header className="api-docs-hero">
          <div className="api-docs-intro">
            <span className="api-book"><Glyph icon={BookOpen} size={22} /></span>
            <h1>{apiOverview.title}</h1>
            <p>{apiOverview.description}</p>
            {quickstart ? (
              <a className="api-start-link" href={"#" + endpointPath(quickstart.endpoint.id)}>
                查看模型网关示例 <Glyph icon={ArrowRight} size={15} />
              </a>
            ) : null}
          </div>
          {quickstart ? (
            <div className="api-hero-sample">
              <Sample label="获取可用模型" caption="cURL" text={quickstart.endpoint.request} format="shell" />
            </div>
          ) : null}
        </header>
      ) : (
        <nav className="api-docs-breadcrumb" aria-label="文档位置">
          <a href={"#" + DOCS_PATH} onClick={() => setQuery("")}><Glyph icon={BookOpen} size={17} />接口文档</a>
          {current ? <><Glyph icon={ChevronRight} size={13} /><span>{current.section.label}</span></> : null}
        </nav>
      )}
      <div className="api-docs-layout">
        <aside className="api-index" data-expanded={indexOpen}>
          <div className="api-index-title">
            <span><Glyph icon={List} size={17} /> 接口目录</span>
            <button type="button" className="api-index-toggle" aria-expanded={indexOpen} aria-controls="api-index-links" onClick={() => setIndexOpen(!indexOpen)}>
              <span>{indexOpen ? "收起目录" : "展开目录"}</span>
              <Glyph icon={ChevronDown} size={15} />
            </button>
          </div>
          <form className="api-search" role="search" onSubmit={chooseFirstMatch}>
            <Glyph icon={Search} size={16} />
            <input
              ref={searchRef}
              type="search"
              aria-label="搜索接口"
              aria-controls="api-index-links"
              placeholder="搜索接口或路径"
              value={query}
              onChange={(event) => { setQuery(event.target.value); setIndexOpen(true); }}
            />
            {query ? (
              <button type="button" aria-label="清除搜索" onClick={() => { setQuery(""); searchRef.current?.focus(); }}>
                <Glyph icon={X} size={15} />
              </button>
            ) : null}
          </form>
          <nav className="api-index-links" id="api-index-links" aria-label="接口目录">
            {!words.length ? (
              <a className="api-index-home" href={"#" + DOCS_PATH} aria-current={showOverview ? "page" : undefined} onClick={() => setIndexOpen(false)}>
                <Glyph icon={BookOpen} size={16} /> 接入概览
              </a>
            ) : (
              <p className="api-search-count" role="status">{matches.length ? `找到 ${matches.length} 个接口` : "没有找到接口，请尝试名称、HTTP 方法或路径。"}</p>
            )}
            {apiDocumentation.map((section) => {
              const group = matches.filter((entry) => entry.section === section);
              if (!group.length) return null;
              return (
                <div className="api-index-group" key={section.id}>
                  <h2>{section.label}<span>{group.length}</span></h2>
                  <ul>
                    {group.map(({ endpoint }) => (
                      <li key={endpoint.id}>
                        <a href={"#" + endpointPath(endpoint.id)} title={endpoint.method + " " + endpoint.path} aria-current={endpointId === endpoint.id ? "page" : undefined} onClick={() => setIndexOpen(false)}>
                          <Method method={endpoint.method} />
                          <span>{endpoint.title}</span>
                        </a>
                      </li>
                    ))}
                  </ul>
                </div>
              );
            })}
          </nav>
        </aside>
        {showOverview ? <DocumentationOverview /> : current ? (
          <EndpointDetails endpoint={current.endpoint} key={current.endpoint.id} />
        ) : (
          <div className="api-missing">
            <Glyph icon={CircleAlert} size={23} />
            <h1>找不到此接口</h1>
            <p>可以从目录选择接口，或返回接入概览。</p>
            <a href={"#" + DOCS_PATH}>返回接入概览 <Glyph icon={ArrowRight} size={14} /></a>
          </div>
        )}
      </div>
    </div>
  );
}
