import type { FollowDownload } from "@flanksource/clicky-ui";
import { mountPath } from "./mount";

const PROFILE_PATH = `${mountPath}/api/v1/profile/`;

/** The server follows the downloads of saved profiles, each under an id its address carries. */
export const followProfileDownload: FollowDownload = (url, id) => {
  const target = new URL(url, window.location.origin);
  if (target.origin !== window.location.origin || !target.pathname.startsWith(PROFILE_PATH)) return undefined;
  target.searchParams.set("__export", id);
  return {
    url: `${target.pathname}${target.search}`,
    statusUrl: `${mountPath}/api/v1/profile-export/${id}`,
  };
};
