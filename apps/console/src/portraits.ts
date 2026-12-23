export interface Option { id: string; name: string }
export interface Grant { teamId: string; groupIds: string[]; modelIds: string[] }
export interface Connection { project: string; providerId: string; accessKey: string; secretKey: string }
export interface Library {
  version: string;
  configured: boolean;
  environment: boolean;
  canSave: boolean;
  project: string;
  providerId: string;
  lastSuccess: string;
  syncError: string;
  active: number;
  total: number;
  teams: Option[];
  providers: Option[];
  groups: Option[];
  models: (Option & { providerId: string })[];
  grants: Grant[];
}
export interface Portrait {
  name: string;
  groupId: string;
  group: string;
  preview?: string;
  status: string;
}
export interface Usage {
  id: string;
  requestId?: string;
  key: string;
  teamId: string;
  modelId: string;
  name: string;
  group: string;
  status: string;
  entry: string;
  createdAt: string;
}
export function connectionPayload(state: Library, source: Connection) {
  const project = source.project.trim();
  const accessKey = source.accessKey.trim();
  const secretKey = source.secretKey.trim();
  const changed = project !== state.project || source.providerId !== state.providerId || accessKey || secretKey;
  return { version: state.version, project, providerId: source.providerId, accessKey, secretKey, grants: changed ? [] : state.grants };
}
export function grantError(grants: Grant[]) {
  const teams = new Set<string>();
  for (const grant of grants) {
    if (!grant.teamId) return "请选择团队。";
    if (teams.has(grant.teamId)) return "每个团队只能配置一次。";
    if (!grant.groupIds.length || !grant.modelIds.length) return "每个团队至少需要一个分组和一个模型。要撤销授权，请移除团队。";
    teams.add(grant.teamId);
  }
  return "";
}
export function toggleId(ids: string[], id: string) {
  return ids.includes(id) ? ids.filter((v) => v !== id) : [...ids, id];
}
