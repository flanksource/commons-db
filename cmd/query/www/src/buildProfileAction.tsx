import {
  Button,
  Icon,
  useOperations,
  useRouter,
  type OperationsApiClient,
} from "@flanksource/clicky-ui";
import { UiMagicWand } from "@flanksource/clicky-ui/icons";
import { useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { ProfileWizard, profileRoute } from "@flanksource/clicky-ui/profiles";
import { PROFILES_QUERY_KEY } from "./profilesQuery";
import {
  buildProfileInitialValue,
  findProfileCreateOperation,
} from "./profileCreateOperation";

type BuildProfileButtonProps = {
  client: OperationsApiClient;
  connectionName?: string;
  providerType?: string;
  providerOptions?: Record<string, unknown>;
  profileQuery?: string;
  /** A whole profile to open the wizard on, in place of one built from the fields above. */
  draft?: Record<string, unknown>;
  label?: string;
  variant?: "default" | "outline";
};

export function BuildProfileButton({
  client,
  connectionName,
  providerType,
  providerOptions,
  profileQuery,
  draft,
  label = "New Profile",
  variant = "default",
}: BuildProfileButtonProps) {
  const queryClient = useQueryClient();
  const { navigate } = useRouter();
  const { operations, isLoading } = useOperations(client);
  const createAction = findProfileCreateOperation(operations);
  const [open, setOpen] = useState(false);
  const initialValue = useMemo<Record<string, unknown>>(
    () => draft ?? buildProfileInitialValue(connectionName, providerType, providerOptions, profileQuery),
    [connectionName, draft, profileQuery, providerOptions, providerType],
  );

  return (
    <>
      <Button
        type="button"
        size="sm"
        variant={variant}
        disabled={isLoading || !createAction}
        title={
          createAction
            ? "Build a query profile from a saved connection"
            : "Profile creation is unavailable"
        }
        onClick={() => setOpen(true)}
      >
        <Icon icon={UiMagicWand} className="size-4" />
        {label}
      </Button>

      {open && createAction ? (
        <ProfileWizard
          client={client}
          action={createAction}
          initialValue={initialValue}
          onClose={() => setOpen(false)}
          onSuccess={async (name?: string) => {
            setOpen(false);
            await Promise.all([
              queryClient.invalidateQueries({ queryKey: ["openapi-spec"] }),
              queryClient.invalidateQueries({ queryKey: ["operation-list"] }),
              queryClient.invalidateQueries({ queryKey: ["logs-entity-names"] }),
              queryClient.invalidateQueries({ queryKey: PROFILES_QUERY_KEY }),
            ]);
            // Its surface exists only once the spec above has been read again.
            if (name) navigate(profileRoute(name));
          }}
        />
      ) : null}
    </>
  );
}
