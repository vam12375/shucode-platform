export type ApiMethod = "GET" | "POST" | "PATCH" | "PUT" | "DELETE";

export interface ApiParameter {
  name: string;
  location: "Header" | "Path" | "Query" | "Body";
  type: string;
  required: boolean;
  description: string;
}

export interface ApiError {
  status: number;
  code: string;
  description: string;
}

export interface ApiEndpoint {
  id: string;
  method: ApiMethod;
  path: string;
  title: string;
  description: string;
  auth: string;
  parameters?: readonly ApiParameter[];
  request: string;
  response: string;
  responseStatus: string;
  errors?: readonly ApiError[];
  notes?: readonly string[];
}

export interface ApiDocSection {
  id: string;
  label: string;
  description: string;
  endpoints: readonly ApiEndpoint[];
}

export const apiOverview = {
  title: "API 文档",
  description: "查阅门道常用接口的鉴权、参数、响应和错误处理。将示例中的环境变量设为当前部署的地址和凭据后，即可在终端运行。",
  connection: [
    {
      title: "平台 API",
      value: "$MENDAO_API_ORIGIN",
      description: "客户端配置、设备授权和额度查询。地址只填写协议、主机及可选端口。",
    },
    {
      title: "模型网关",
      value: "$MENDAO_GATEWAY_ORIGIN",
      description: "使用 $MENDAO_DEVICE_TOKEN 调用模型接口。网关地址可从客户端的用户配置获取。",
    },
    {
      title: "控制台 API",
      value: "$MENDAO_CONSOLE_ORIGIN",
      description: "默认与平台 API 同源。请求示例使用 $MENDAO_CONSOLE_SESSION 中的当前登录会话。",
    },
  ],
};

const deviceAuth = "设备凭据。使用 Authorization: Bearer <token> 或 x-api-key: <token>。";
const openAIGatewayAuth = "控制台签发的个人 API Key 或门道设备凭据。使用 Authorization: Bearer <token>。";
const personalKeyBillingNote = "个人 API Key 固定使用个人余额。x-mendao-billing-binding 仅适用于设备凭据。";
const pollAuth = "使用 Authorization: Bearer <poll_token>，轮询凭据由客户端生成。";
const consoleAuth = "控制台 Cookie 会话（mendao_session）。";
const bodyHeader = "-H 'Content-Type: application/json'";
const deviceHeader = '-H "Authorization: Bearer $MENDAO_DEVICE_TOKEN"';
const pollHeader = '-H "Authorization: Bearer $MENDAO_POLL_TOKEN"';
const consoleCookie = '-b "mendao_session=$MENDAO_CONSOLE_SESSION"';
const standardResponse = "200 OK · application/json";

function curl(url: string, ...options: string[]): string {
  return ['curl "' + url + '"', ...options].join(" \\" + "\n  ");
}

function json(value: unknown): string {
  return JSON.stringify(value, null, 2);
}

function jsonBody(value: unknown): string {
  return "--data-raw '" + json(value).replaceAll("'", "'\\''") + "'";
}

function envelope(data: unknown): string {
  return json({ code: 0, data });
}

function parameter(
  location: ApiParameter["location"],
  name: string,
  type: string,
  required: boolean,
  description: string,
): ApiParameter {
  return { name, location, type, required, description };
}

function error(status: number, code: string, description: string): ApiError {
  return { status, code, description };
}

const unauthorizedDevice = error(401, "401", "设备凭据缺失、失效、过期或已吊销，或所属账号不可用。");
const billingErrors = [
  unauthorizedDevice,
  error(403, "403", "当前个人或团队消费账户不可用。"),
  error(409, "409", "账号存在多个有效团队，需要管理员明确团队归属。"),
];
const unauthorizedConsole = error(401, "401", "登录会话缺失或已失效。");
const unauthorizedGateway = error(401, "authentication_error", "网关凭据缺失、失效、过期或已吊销。");
const gatewayBillingErrors = [
  unauthorizedGateway,
  error(403, "permission_error", "账号、当前消费账户或消费会话绑定不可用。"),
  error(409, "permission_error", "账号存在多个有效团队，无法确定消费归属。"),
];
const gatewayInferenceErrors = [
  error(400, "invalid_request_error", "请求体无效、缺少 model 或请求参数不合法。"),
  ...gatewayBillingErrors,
  error(403, "permission_error", "团队未授权使用所选模型。"),
  error(404, "not_found_error", "模型未启用，或当前协议没有可用上游路由。"),
  error(409, "invalid_request_error", "x-request-id 已存在，重复请求被拒绝。"),
  error(413, "invalid_request_error", "请求体超过 32 MiB。"),
  error(429, "rate_limit_error", "触发请求频率、Token 速率或并发限制，或余额、预算不足。"),
  error(503, "api_error", "模型计费配置无效，网关在调用上游前拒绝请求。"),
];

const bodyModel = parameter("Body", "model", "string", true, "平台模型 ID。选择已启用且兼容当前协议的模型。");
const bodyStream = parameter("Body", "stream", "boolean", false, "传 true 时请求 SSE 流式响应。");
const headerRequestId = parameter("Header", "x-request-id", "string", false, "请求标识，最多 128 字节。省略时由网关生成，重复标识会收到 409。");
const headerBillingBinding = parameter("Header", "x-mendao-billing-binding", "string", false, "已建立的消费会话绑定 ID。省略时按账号当前消费模式确定归属。");

const gatewayResponseStatus = "200 OK · application/json 或 text/event-stream";
const protocolResponseNote = "响应采用所选协议的格式。具体内容、可选字段与用量由模型及上游提供。";
const replaceModelNote = "将示例中的 MODEL_ID 换成当前协议可用的模型 ID。";
const openAIErrorNote = '网关生成的 OpenAI 错误形如 {"error":{"type":"authentication_error","message":"…","code":null}}。';
const anthropicErrorNote = '网关生成的 Anthropic 错误形如 {"type":"error","error":{"type":"authentication_error","message":"…"}}。';

const usageFilters = [
  parameter("Query", "teamId", "UUID", false, "按可访问团队筛选。"),
  parameter("Query", "userId", "string", false, "系统管理员及团队管理者可按用户 ID 筛选，普通成员仅查看自己的用量。"),
  parameter("Query", "from", "datetime", false, "起始时刻。无时区的 YYYY-MM-DDTHH:mm:ss 按 UTC 解析，也接受 RFC 3339。"),
  parameter("Query", "to", "datetime", false, "结束时刻。格式与 from 相同。"),
  parameter("Query", "model", "string", false, "按模型筛选。"),
  parameter("Query", "status", "ok | error | aborted", false, "请求状态。"),
  parameter("Query", "providerId", "UUID", false, "系统管理员可按供应商筛选。"),
  parameter("Query", "requestId", "string", false, "请求标识，最多 200 字节。"),
];

const demoUserId = "d52a0827-635a-4bf7-8dd7-19576b4f1844";
const demoTeamId = "48f59eb0-fad8-4f09-8060-d38658fe8ab2";
const demoFlowId = "f4c71d65-823c-47d0-b002-d4bd52554ae3";
const demoTokenId = "5bdf3529-9fbb-4095-aa16-456df5eef400";
const platformUser = { id: demoUserId, email: "developer@example.com", display_name: "示例用户" };
const consoleUser = {
  id: demoUserId,
  email: "developer@example.com",
  displayName: "示例用户",
  role: "user",
  disabledAt: null,
  createdAt: "2026-12-01T01:00:00.000Z",
};

const desktop: ApiDocSection = {
  id: "desktop",
  label: "客户端 API",
  description: "授权设备，读取账号、模型配置和消费余额，并订阅配置变更。",
  endpoints: [
    {
      id: "device-auth-init",
      method: "POST",
      path: "/api/v1/platform/auth/init",
      title: "初始化设备授权",
      description: "生成一次性登录流程，让用户在浏览器中确认设备登录。随后用同一轮询凭据查询流程状态。",
      auth: pollAuth,
      parameters: [
        parameter("Header", "Authorization", "Bearer", true, "携带至少 32 字节的随机轮询凭据。"),
        parameter("Body", "device_name", "string", false, "设备名称，去除首尾空白后最多 120 个字符。"),
        parameter("Body", "platform", "string", false, "平台标识，去除首尾空白后最多 60 个字符。"),
      ],
      request: curl(
        "$MENDAO_API_ORIGIN/api/v1/platform/auth/init",
        "-X POST",
        pollHeader,
        bodyHeader,
        jsonBody({ device_name: "我的桌面设备", platform: "darwin" }),
      ),
      responseStatus: standardResponse,
      response: envelope({
        flow_id: demoFlowId,
        authorize_url: "https://app.example.com/app/platform/login?flow_id=" + demoFlowId,
        expires_at: 1796433000,
        poll_interval_sec: 3,
      }),
      errors: [
        error(400, "400", "轮询凭据缺失或过短，或请求参数不合法。"),
        error(413, "413", "请求体超过 64 KiB。"),
        error(429, "429", "初始化请求过于频繁，请稍后重试。"),
      ],
      notes: [
        "可用 openssl rand -hex 32 生成 MENDAO_POLL_TOKEN。将响应中的 flow_id 赋给 MENDAO_FLOW_ID，并在浏览器中打开 authorize_url。",
        "登录流程有效期为 10 分钟，expires_at 为 Unix 秒。",
      ],
    },
    {
      id: "device-auth-poll",
      method: "GET",
      path: "/api/v1/platform/auth/poll/{flowId}",
      title: "轮询设备授权状态",
      description: "等待用户授权。读取到 authorized 时保存本次签发的设备凭据。",
      auth: pollAuth,
      parameters: [
        parameter("Path", "flowId", "UUID", true, "初始化接口返回的 flow_id。"),
        parameter("Header", "Authorization", "Bearer", true, "与初始化接口相同的轮询凭据。"),
      ],
      request: curl("$MENDAO_API_ORIGIN/api/v1/platform/auth/poll/$MENDAO_FLOW_ID", pollHeader),
      responseStatus: standardResponse,
      response: envelope({
        status: "authorized",
        credentials: { token: "<DEVICE_TOKEN>", token_id: demoTokenId, token_hint: "<TOKEN_HINT>" },
        user: platformUser,
        teams: [{ id: demoTeamId, name: "示例团队", role: "member" }],
      }),
      errors: [
        error(400, "400", "缺少轮询凭据。"),
        error(403, "403", "轮询凭据不匹配，或授权账号不可用。"),
        error(404, "404", "登录流程不存在。"),
        error(503, "503", "平台暂时无法签发设备凭据。"),
      ],
      notes: [
        "按 poll_interval_sec 轮询。pending 表示继续等待。denied、expired、consumed 均为结束状态，这几种响应的 data 仅包含 status。",
        "设备凭据只随 authorized 响应返回一次。将 credentials.token 用作后续请求的 MENDAO_DEVICE_TOKEN。",
      ],
    },
    {
      id: "platform-account",
      method: "GET",
      path: "/api/v1/platform/account",
      title: "查询设备所属账号",
      description: "验证设备登录状态并读取账号 ID、邮箱和显示名称。",
      auth: deviceAuth,
      request: curl("$MENDAO_API_ORIGIN/api/v1/platform/account", deviceHeader),
      responseStatus: standardResponse,
      response: envelope(platformUser),
      errors: [unauthorizedDevice],
    },
    {
      id: "client-configs",
      method: "GET",
      path: "/api/v1/client/configs",
      title: "读取公开客户端配置",
      description: "按部署配置返回反馈入口、内置供应商配置下载地址、最低版本要求和插件商店顺序。",
      auth: "无需鉴权。",
      request: curl("$MENDAO_API_ORIGIN/api/v1/client/configs"),
      responseStatus: standardResponse,
      response: envelope({ configs: {} }),
      notes: [
        "configs 中按配置出现 feedbackUrl、builtin_provider_config_json、forceUpdate 和 pluginStoreOrder。",
        "/n/configs 是同一接口的兼容路径。",
      ],
    },
    {
      id: "client-user-config",
      method: "GET",
      path: "/api/v1/client/user-config",
      title: "同步用户模型配置",
      description: "读取当前消费账户允许使用的模型和网关连接配置。客户端按配置中的标识合并平台托管供应商。",
      auth: deviceAuth,
      parameters: [
        parameter("Header", "If-None-Match", "ETag", false, "填写上次响应中的 ETag。内容相同时返回 304，响应体为空。"),
        parameter("Query", "provisioningVersion", "1 | 3", false, "省略时返回 v1。传入 3 返回 v3，各版本使用独立 ETag。"),
      ],
      request: curl("$MENDAO_API_ORIGIN/api/v1/client/user-config?provisioningVersion=3", "-i", deviceHeader),
      responseStatus: "200 OK · application/json 或 304 Not Modified",
      response: envelope({
        envelope: {
          schemaVersion: 3,
          syncId: "ucfg_v3_9ab1cbe2161b23fb952370b77f4bb6766a39554e",
          personalConfig: {
            providerConfigRules: {
              providerRules: [{
                providerId: "platform:gateway",
                providerName: "Mendao Platform",
                enabled: true,
                config: {
                  group: "standard-personal",
                  access: { type: "api-key", apiKey: "<DEVICE_TOKEN>" },
                  api: { type: "openai-chat-completions", baseUrl: "https://gateway.example.com" },
                  personalModelIds: ["MODEL_ID"],
                  modelOrder: ["MODEL_ID"],
                  visibility: "visible",
                },
              }],
            },
            modelConfigRules: {
              providerModelRules: [{
                providerId: "platform:gateway",
                modelId: "MODEL_ID",
                apiType: "openai-chat-completions",
                config: { enabled: true, displayName: "示例模型" },
              }],
              manualProviderModelRules: [],
            },
            providerOrder: ["platform:gateway"],
            defaultModelSelection: { providerId: "platform:gateway", modelId: "MODEL_ID" },
          },
          credentials: [],
        },
      }),
      errors: billingErrors,
      notes: [
        "v1 信封包含 accountSettings，v3 信封省略该字段。",
        "模型实际使用的协议以对应 providerModelRules 项的 apiType 为准。",
        "响应包含设备凭据时，凭据位于供应商规则的 config.access.apiKey。",
      ],
    },
    {
      id: "client-credit",
      method: "GET",
      path: "/api/v1/client/credit",
      title: "读取消费账户额度",
      description: "查询当前个人或团队消费账户的额度、已结算用量和余额。",
      auth: deviceAuth,
      request: curl("$MENDAO_API_ORIGIN/api/v1/client/credit", deviceHeader),
      responseStatus: standardResponse,
      response: envelope({
        teamId: demoTeamId,
        teamName: "示例团队",
        unlimited: false,
        quotaCredits: "100.00000000",
        usedCredits: "25.00000000",
        reservedCredits: "0.00000000",
        remainingCredits: "75.00000000",
        usedRatio: 0.25,
      }),
      errors: billingErrors,
      notes: [
        "额度字段使用十进制字符串，已用比例在 0 至 1 之间。",
        "余额按已结算用量计算，可为负数。reservedCredits 供兼容使用，固定返回 0.00000000。",
      ],
    },
    {
      id: "client-events",
      method: "GET",
      path: "/api/v1/client/events",
      title: "订阅客户端配置事件",
      description: "通过 SSE 接收配置和偏好变更提醒。收到变更后重新读取对应配置。",
      auth: deviceAuth,
      request: curl("$MENDAO_API_ORIGIN/api/v1/client/events", "-N", deviceHeader),
      responseStatus: "200 OK · text/event-stream",
      response: [
        "retry: 5000",
        'data: {"type":"hello"}',
        "",
        "event: config.changed",
        'data: {"type":"config.changed","domains":["models"]}',
        "",
        "event: preferences.changed",
        'data: {"type":"preferences.changed","domain":"preferences"}',
        "",
        "event: ping",
        "data:",
        "",
        "",
      ].join("\n"),
      errors: [unauthorizedDevice],
      notes: ["连接建立时先收到 hello。retry 以毫秒计，空闲时会收到 ping。"],
    },
    {
      id: "electron-manifest",
      method: "GET",
      path: "/api/v1/releases/electron/manifest",
      title: "读取桌面更新清单",
      description: "获取 Electron 更新清单。当前服务返回占位版本 0.0.0。",
      auth: "无需鉴权。",
      request: curl("$MENDAO_API_ORIGIN/api/v1/releases/electron/manifest"),
      responseStatus: "200 OK · text/yaml",
      response: "version: 0.0.0\n",
    },
  ],
};

const gateway: ApiDocSection = {
  id: "gateway",
  label: "模型网关",
  description: "查询可见模型，并按 OpenAI Responses、Chat Completions 或 Anthropic Messages 协议发起推理。",
  endpoints: [
    {
      id: "gateway-models",
      method: "GET",
      path: "/v1/models",
      title: "列出平台模型",
      description: "返回当前消费账户允许访问的已启用模型。模型 ID 可用于相应协议的推理接口。",
      auth: openAIGatewayAuth,
      parameters: [headerBillingBinding],
      request: curl("$MENDAO_GATEWAY_ORIGIN/v1/models", deviceHeader),
      responseStatus: standardResponse,
      response: json({
        object: "list",
        data: [{
          id: "MODEL_ID",
          object: "model",
          display_name: "示例模型",
          created: 1796432400,
          owned_by: "mendao-platform",
        }],
      }),
      errors: gatewayBillingErrors,
      notes: [
        "使用个人 API Key 时，列表仅包含配置了可用 Chat Completions 或 Responses 上游的模型，每个模型的 supported_endpoints 列出可调用的路径。",
        personalKeyBillingNote,
        "列表采用 OpenAI 兼容格式。客户端可通过用户配置中的 apiType 查看对应模型的协议。",
        openAIErrorNote,
      ],
    },
    {
      id: "gateway-responses",
      method: "POST",
      path: "/v1/responses",
      title: "创建 Responses 响应",
      description: "按 OpenAI Responses 协议提交输入，接收 JSON 或 SSE。兼容的上游支持后台生成。",
      auth: openAIGatewayAuth,
      parameters: [
        bodyModel,
        parameter("Body", "input", "string | array", true, "文本输入或 Responses 格式输入项。"),
        parameter("Body", "max_output_tokens", "integer", false, "输出 Token 上限。"),
        bodyStream,
        parameter("Body", "background", "boolean", false, "传 true 时创建后台任务，需要设备凭据及支持此模式的模型上游。"),
        headerRequestId,
        headerBillingBinding,
      ],
      request: curl(
        "$MENDAO_GATEWAY_ORIGIN/v1/responses",
        "-X POST",
        deviceHeader,
        bodyHeader,
        jsonBody({ model: "MODEL_ID", input: "请用一句话介绍门道。", max_output_tokens: 128 }),
      ),
      responseStatus: gatewayResponseStatus,
      response: json({
        id: "resp_example",
        object: "response",
        created_at: 1796432400,
        status: "completed",
        model: "MODEL_ID",
        output: [{
          id: "msg_example",
          type: "message",
          status: "completed",
          role: "assistant",
          content: [{ type: "output_text", text: "门道提供可统一管理的模型和创作工具。", annotations: [] }],
        }],
        usage: {
          input_tokens: 16,
          input_tokens_details: { cached_tokens: 0 },
          output_tokens: 18,
          output_tokens_details: { reasoning_tokens: 0 },
          total_tokens: 34,
        },
      }),
      errors: gatewayInferenceErrors,
      notes: [
        personalKeyBillingNote,
        "个人 API Key 仅支持前台、自包含请求。请在当前请求中传入历史消息和附件内容。",
        replaceModelNote, protocolResponseNote, openAIErrorNote,
      ],
    },
    {
      id: "gateway-chat-completions",
      method: "POST",
      path: "/v1/chat/completions",
      title: "创建聊天补全",
      description: "提交 OpenAI Chat Completions 格式的消息，接收模型补全或流式增量。",
      auth: openAIGatewayAuth,
      parameters: [
        bodyModel,
        parameter("Body", "messages", "array", true, "消息列表，每条消息按协议包含 role 和 content。"),
        parameter("Body", "max_completion_tokens", "integer", false, "补全 Token 上限。也可使用 max_tokens，两个字段同时存在时以前者为准。"),
        parameter("Body", "n", "integer", false, "返回结果数，网关接受 1 至 16。"),
        bodyStream,
        headerRequestId,
        headerBillingBinding,
      ],
      request: curl(
        "$MENDAO_GATEWAY_ORIGIN/v1/chat/completions",
        "-X POST",
        deviceHeader,
        bodyHeader,
        jsonBody({ model: "MODEL_ID", messages: [{ role: "user", content: "你好" }] }),
      ),
      responseStatus: gatewayResponseStatus,
      response: json({
        id: "chatcmpl-example",
        object: "chat.completion",
        created: 1796432400,
        model: "MODEL_ID",
        choices: [{ index: 0, message: { role: "assistant", content: "你好，有什么我可以帮忙的？" }, finish_reason: "stop" }],
        usage: { prompt_tokens: 8, completion_tokens: 11, total_tokens: 19 },
      }),
      errors: gatewayInferenceErrors,
      notes: [
        personalKeyBillingNote,
        replaceModelNote,
        protocolResponseNote,
        openAIErrorNote,
        "流式请求可在 curl 中加入 -N，网关会向上游请求返回流式用量。",
      ],
    },
    {
      id: "gateway-messages",
      method: "POST",
      path: "/v1/messages",
      title: "创建 Anthropic 消息",
      description: "提交 Anthropic Messages 格式的消息。请求需要匹配支持该协议的模型。",
      auth: deviceAuth,
      parameters: [
        parameter("Header", "anthropic-version", "string", false, "上游 Anthropic API 协议版本。省略时由网关使用配置的版本。"),
        parameter("Header", "anthropic-beta", "string", false, "传给上游的 Anthropic Beta 功能标识。"),
        bodyModel,
        parameter("Body", "messages", "array", true, "按 Anthropic 消息协议组织的用户与助手消息。"),
        parameter("Body", "max_tokens", "integer", true, "生成 Token 上限。"),
        bodyStream,
        headerRequestId,
        headerBillingBinding,
      ],
      request: curl(
        "$MENDAO_GATEWAY_ORIGIN/v1/messages",
        "-X POST",
        '-H "x-api-key: $MENDAO_DEVICE_TOKEN"',
        "-H 'anthropic-version: 2023-06-01'",
        bodyHeader,
        jsonBody({ model: "MODEL_ID", max_tokens: 128, messages: [{ role: "user", content: "你好" }] }),
      ),
      responseStatus: gatewayResponseStatus,
      response: json({
        id: "msg_example",
        type: "message",
        role: "assistant",
        model: "MODEL_ID",
        content: [{ type: "text", text: "你好，有什么我可以帮忙的？" }],
        stop_reason: "end_turn",
        stop_sequence: null,
        usage: { input_tokens: 8, output_tokens: 11 },
      }),
      errors: gatewayInferenceErrors,
      notes: [replaceModelNote, protocolResponseNote, anthropicErrorNote],
    },
    {
      id: "gateway-response-retrieve",
      method: "GET",
      path: "/v1/responses/{responseID}",
      title: "查询后台 Responses 任务",
      description: "用创建响应时得到的 ID 查询后台任务。任务只能由所属账号和消费账户读取。",
      auth: deviceAuth,
      parameters: [
        parameter("Path", "responseID", "string", true, "创建后台响应时返回的 id。"),
        headerBillingBinding,
      ],
      request: curl("$MENDAO_GATEWAY_ORIGIN/v1/responses/$MENDAO_RESPONSE_ID", deviceHeader),
      responseStatus: standardResponse,
      response: json({
        id: "resp_example",
        object: "response",
        created_at: 1796432400,
        model: "MODEL_ID",
        status: "in_progress",
        output: [],
        usage: null,
      }),
      errors: [
        ...gatewayBillingErrors,
        error(404, "not_found_error", "任务 ID 无效、任务不存在或不归当前账号及消费账户所有。"),
        error(409, "conflict_error", "后台任务的上游地址暂无法确认。"),
        error(502, "api_error", "后台任务供应商暂时不可用或响应异常。"),
      ],
      notes: [protocolResponseNote, openAIErrorNote],
    },
    {
      id: "gateway-health",
      method: "GET",
      path: "/healthz",
      title: "检查服务存活",
      description: "确认网关 HTTP 进程可以响应。平台 API 也提供同名接口。",
      auth: "无需鉴权。",
      request: curl("$MENDAO_GATEWAY_ORIGIN/healthz"),
      responseStatus: standardResponse,
      response: json({ ok: true }),
      notes: ["此检查的响应只反映 HTTP 进程存活。"],
    },
  ],
};

const consoleSection: ApiDocSection = {
  id: "console",
  label: "控制台 API",
  description: "通过控制台登录会话读取账号、团队和用量。查询结果受当前会话权限约束。",
  endpoints: [
    {
      id: "console-auth-me",
      method: "GET",
      path: "/console/api/auth/me",
      title: "读取当前控制台会话",
      description: "读取登录用户、可访问团队及系统管理员的双重验证设置状态。",
      auth: consoleAuth,
      request: curl("$MENDAO_CONSOLE_ORIGIN/console/api/auth/me", consoleCookie),
      responseStatus: standardResponse,
      response: envelope({ user: consoleUser, memberships: [], mfaSetupRequired: false }),
      errors: [unauthorizedConsole],
      notes: [
        "已登录的控制台可用同源 fetch，并设置 credentials: \"include\" 让浏览器自动发送会话 Cookie。",
        "平台管理权限由 user.platformAccess 表示。",
      ],
    },
    {
      id: "console-teams",
      method: "GET",
      path: "/console/api/teams",
      title: "列出可访问团队",
      description: "读取权限范围内的团队额度、成员角色和速率限制。",
      auth: consoleAuth,
      request: curl("$MENDAO_CONSOLE_ORIGIN/console/api/teams", consoleCookie),
      responseStatus: standardResponse,
      response: envelope({
        teams: [{
          id: demoTeamId,
          name: "示例团队",
          quotaCredits: "100.00000000",
          usedCredits: "25.00000000",
          reservedCredits: "0.00000000",
          unlimited: false,
          createdAt: "2026-12-01T01:00:00.000Z",
          disabledAt: null,
          memberCount: 3,
          memberRole: "member",
          rpmLimit: 120,
          tpmLimit: 100000,
          concurrencyLimit: 8,
        }],
      }),
      errors: [unauthorizedConsole],
    },
    {
      id: "console-usage",
      method: "GET",
      path: "/console/api/usage",
      title: "查询用量记录",
      description: "分页读取用量明细，同时返回符合筛选条件的汇总与可选模型。",
      auth: consoleAuth,
      parameters: [
        ...usageFilters,
        parameter("Query", "limit", "integer", false, "每页记录数，默认 100，上限 500。"),
        parameter("Query", "cursor", "string", false, "上一页返回的 nextCursor。缺省时读取首页。"),
      ],
      request: curl(
        "$MENDAO_CONSOLE_ORIGIN/console/api/usage",
        consoleCookie,
        "--get",
        "--data-urlencode 'limit=20'",
        "--data-urlencode 'status=ok'",
      ),
      responseStatus: standardResponse,
      response: envelope({ aggregates: [], records: [], nextCursor: null, modelOptions: [], costSummary: null }),
      errors: [
        unauthorizedConsole,
        error(400, "400", "分页游标、状态、团队或供应商 ID 无效，或请求标识过长。"),
        error(403, "403", "无权读取所请求的用量范围。"),
        error(409, "409", "账号存在多个团队归属，需要指定 teamId。"),
      ],
      notes: [
        "nextCursor 为 null 表示已到末页。继续分页时保持原筛选条件。",
        "明细接口只应用可解析的时间参数。costSummary 面向系统管理员。",
      ],
    },
    {
      id: "console-usage-series",
      method: "GET",
      path: "/console/api/usage/series",
      title: "查询用量趋势",
      description: "按小时或天汇总请求量、Token、额度和延迟。",
      auth: consoleAuth,
      parameters: [
        ...usageFilters,
        parameter("Query", "granularity", "day | hour", false, "分桶粒度。默认 day。"),
      ],
      request: curl(
        "$MENDAO_CONSOLE_ORIGIN/console/api/usage/series",
        consoleCookie,
        "--get",
        "--data-urlencode 'granularity=day'",
        "--data-urlencode 'from=2026-12-01T00:00:00'",
        "--data-urlencode 'to=2026-12-05T00:00:00'",
      ),
      responseStatus: standardResponse,
      response: envelope({
        series: [{
          bucketStart: "2026-12-02T00:00:00",
          requests: 18,
          inputTokens: 19437,
          outputTokens: 9732,
          cacheReadTokens: 384,
          cacheCreationTokens: 0,
          creditsMicro: 1200000,
          latencyMsSum: 40824,
        }],
      }),
      errors: [
        unauthorizedConsole,
        error(400, "400", "粒度或筛选参数不合法，起止时间顺序颠倒，或查询范围过长。"),
        error(403, "403", "无权读取所请求的用量范围。"),
        error(409, "409", "账号存在多个团队归属，需要指定 teamId。"),
      ],
      notes: [
        "bucketStart 使用 Asia/Shanghai 墙钟时间。天桶在上海时间午夜开始，对应前一日 UTC 16:00。",
        "同时提供 from 和 to 时，小时粒度最多查询 31 天，全部粒度最多查询 3660 天。",
      ],
    },
  ],
};

const mediaGenerationRequest = {
  requestId: "generate-example-001",
  intent: "generate",
  kind: "image",
  prompt: "海边日落，海鸟掠过水面",
  assetIds: [],
  modelId: "IMAGE_MODEL_ID",
  resolution: "2K",
  aspectRatio: "1:1",
  duration: 0,
  count: 1,
};
const mediaGenerationPath = "$MENDAO_API_ORIGIN/api/v1/media/agent/generations";
const mediaGenerationState = envelope({
  requestId: mediaGenerationRequest.requestId,
  status: "queued",
  stage: "queued",
  cancelRequested: false,
  quoteMicro: 100000,
  chargedMicro: 0,
  cloudArchive: "unknown",
  assets: [],
});
const mediaBillingError = error(403, "403", "当前消费账户或会话绑定不可用。");
const mediaConfirmationError = error(503, "503", "msg 为 media_confirmation_unavailable，当前无法签发或验证报价凭据。");

const mediaSection: ApiDocSection = {
  id: "media",
  label: "媒体 API",
  description: "查找图片和视频模型，完成媒体生成报价、确认及任务查询。",
  endpoints: [
    {
      id: "media-overview",
      method: "GET",
      path: "/api/v1/media/overview",
      title: "读取媒体目录",
      description: "查询当前消费账户可用的媒体模型、视频模板、素材、制作单和画布生成记录。",
      auth: deviceAuth,
      parameters: [headerBillingBinding],
      request: curl("$MENDAO_API_ORIGIN/api/v1/media/overview", deviceHeader),
      responseStatus: standardResponse,
      response: envelope({
        user: { id: demoUserId, name: "示例用户" },
        team: { id: demoTeamId, name: "示例团队", availableMicro: 75000000, reservedMicro: 0, unlimited: false },
        models: [{ id: "IMAGE_MODEL_ID", name: "示例图像模型", kind: "image", resolutions: ["2K"] }],
        videoTemplates: [],
        videoTestTemplates: [],
        assets: [],
        mediaLibrary: { canReview: false, deletionRequests: [] },
        projects: [],
        generations: [],
        compositionAvailable: true,
        referencePricing: { snapAnyImportMicro: 100000, analysisMicro: 200000 },
        capabilities: { planningResults: true },
        mediaOrigin: "https://media.example.com",
      }),
      errors: [
        unauthorizedDevice,
        mediaBillingError,
        error(503, "503", "msg 为 reference_pricing_unavailable 或 video_templates_unavailable，对应目录当前不可用。"),
      ],
      notes: ["示例节选了模型属性和能力字段。Agent 任务可用生成任务查询接口读取。"],
    },
    {
      id: "media-generation-quote",
      method: "POST",
      path: "/api/v1/media/agent/generations/quote",
      title: "获取媒体生成报价",
      description: "用选定的模型和生成参数获取报价与确认凭据。金额以百万分之一额度为单位。",
      auth: deviceAuth,
      parameters: [
        headerBillingBinding,
        parameter("Body", "requestId", "string", true, "调用方生成的请求标识，最多 200 字节。"),
        parameter("Body", "intent", "generate | edit", true, "新生成或编辑素材。"),
        parameter("Body", "kind", "image | video", true, "图像或视频。"),
        parameter("Body", "prompt", "string", true, "描述所需内容，最多 4000 个字符。"),
        parameter("Body", "assetIds", "string[]", false, "可访问的参考图像 ID。编辑任务至少需要一张，数量受模型约束。"),
        parameter("Body", "modelId", "string", true, "媒体目录返回的模型 ID。"),
        parameter("Body", "resolution", "string", true, "模型支持的分辨率规格。"),
        parameter("Body", "aspectRatio", "string", true, "模型支持的宽高比。"),
        parameter("Body", "duration", "integer", false, "视频时长，单位为秒，视频任务必须填写。图像任务取 0。"),
        parameter("Body", "count", "integer", true, "请求生成 1 至 4 项结果。"),
      ],
      request: curl(
        mediaGenerationPath + "/quote",
        "-X POST",
        deviceHeader,
        bodyHeader,
        jsonBody(mediaGenerationRequest),
      ),
      responseStatus: standardResponse,
      response: envelope({
        requestId: mediaGenerationRequest.requestId,
        quoteMicro: 100000,
        confirmationToken: "<CONFIRMATION_TOKEN>",
        currency: "credit",
        expiresAt: "2026-12-05T01:05:00Z",
        modelId: mediaGenerationRequest.modelId,
        modelName: "示例图像模型",
        kind: "image",
        resolution: "2K",
        aspectRatio: "1:1",
        duration: 0,
        count: 1,
      }),
      errors: [
        error(400, "400", "生成参数无效、包含未知字段或超出请求体限制。"),
        unauthorizedDevice,
        mediaBillingError,
        error(422, "422", "查看 msg 中的业务原因，例如 model_not_configured、model_not_allowed 或 media_edit_asset_required。"),
        mediaConfirmationError,
      ],
      notes: [
        "替换 IMAGE_MODEL_ID 和模型参数。为每个新任务使用唯一的 requestId。",
        "确认凭据有效期为 5 分钟，并绑定当前设备、账号、消费账户、请求参数和报价。",
      ],
    },
    {
      id: "media-generation-create",
      method: "POST",
      path: "/api/v1/media/agent/generations",
      title: "确认并创建媒体任务",
      description: "提交原始报价请求、确认凭据和用户同意的额度。返回已创建或已存在的任务状态。",
      auth: deviceAuth,
      parameters: [
        headerBillingBinding,
        parameter("Body", "request", "object", true, "调用报价接口时传入的生成参数。"),
        parameter("Body", "confirmationToken", "string", true, "报价响应中的 data.confirmationToken。"),
        parameter("Body", "expectedQuoteMicro", "integer", true, "用户确认的报价金额，对应 data.quoteMicro。"),
      ],
      request: [
        curl(
          mediaGenerationPath,
          "-X POST",
          deviceHeader,
          bodyHeader,
          "--data-binary @-",
        ) + " <<EOF",
        "{",
        '  "request": ' + json(mediaGenerationRequest).replaceAll("\n", "\n  ") + ",",
        '  "confirmationToken": "$MENDAO_MEDIA_CONFIRMATION_TOKEN",',
        '  "expectedQuoteMicro": $MENDAO_MEDIA_QUOTE_MICRO',
        "}",
        "EOF",
      ].join("\n"),
      responseStatus: standardResponse,
      response: mediaGenerationState,
      errors: [
        unauthorizedDevice,
        mediaBillingError,
        error(409, "409", "确认过期、请求参数变更或报价变化。重新获取报价并确认。"),
        error(422, "422", "msg 为 media_confirmation_invalid 时，确认凭据无效。"),
        mediaConfirmationError,
      ],
      notes: [
        "保持 request 与报价请求一致，并从报价响应设置 MENDAO_MEDIA_CONFIRMATION_TOKEN 和 MENDAO_MEDIA_QUOTE_MICRO。",
        "确认凭据有效期内重复提交相同请求会恢复原任务。使用任务查询接口跟踪后续状态。",
      ],
    },
    {
      id: "media-generation-status",
      method: "GET",
      path: "/api/v1/media/agent/generations/{requestId}",
      title: "查询媒体生成状态",
      description: "查询指定媒体任务的状态、当前阶段、产物和已结算额度。",
      auth: deviceAuth,
      parameters: [
        parameter("Path", "requestId", "string", true, "报价和创建任务时提交的 requestId。"),
        headerBillingBinding,
      ],
      request: curl(mediaGenerationPath + "/$MENDAO_MEDIA_REQUEST_ID", deviceHeader),
      responseStatus: standardResponse,
      response: mediaGenerationState,
      errors: [
        error(400, "400", "请求标识超过 200 字节。"),
        unauthorizedDevice,
        mediaBillingError,
        error(404, "404", "msg 为 media_generation_not_found，当前账号和消费账户下无匹配任务。"),
      ],
      notes: [
        "status 可为 queued、running、completed、failed 或 cancelled。",
        "产物写入 assets。任务生成和归档分别通过 status 与 cloudArchive 反映。",
      ],
    },
  ],
};

export const apiDocumentation: readonly ApiDocSection[] = [desktop, gateway, mediaSection, consoleSection];
