import { useEffect, useMemo, useRef, useState } from 'react';
import { useSelector } from 'react-redux';

import {
  selectAllEnvironments,
  selectCurrentEnvironment,
  useListEnvironmentsQuery
} from '~/app/environments/environmentsApi';
import {
  selectCurrentNamespace,
  selectNamespaces,
  useListNamespacesQuery
} from '~/app/namespaces/namespacesApi';

import { Button } from '~/components/Button';
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle
} from '~/components/Dialog';
import Listbox from '~/components/forms/Listbox';

import { IEnvironment } from '~/types/Environment';
import { INamespace } from '~/types/Namespace';
import { ISelectable } from '~/types/Selectable';

import { useError } from '~/data/hooks/error';
import { getErrorMessage } from '~/utils/helpers';

type SelectableEnvironment = Pick<IEnvironment, 'key' | 'name'> & ISelectable;
type SelectableNamespace = Pick<INamespace, 'key' | 'name'> & ISelectable;

type CopyResourcePanelProps = {
  panelMessage: string | React.ReactNode;
  panelType: string;
  open: boolean;
  setOpen: (open: boolean) => void;
  handleCopy: (target: {
    environmentKey: string;
    namespaceKey: string;
    copyReferencedSegments: boolean;
  }) => Promise<any>;
  onSuccess?: () => void;
  // When non-empty, an "also copy referenced segments" checkbox is shown.
  referencedSegmentKeys?: string[];
};

function toSelectableEnvironment(
  environment: IEnvironment
): SelectableEnvironment {
  return {
    key: environment.key,
    name: environment.name,
    displayValue: environment.name || environment.key
  };
}

function toSelectableNamespace(namespace: INamespace): SelectableNamespace {
  return {
    key: namespace.key,
    name: namespace.name,
    displayValue: namespace.name || namespace.key
  };
}

export default function CopyResourcePanel(props: CopyResourcePanelProps) {
  const {
    open,
    setOpen,
    panelMessage,
    panelType,
    referencedSegmentKeys,
    onSuccess,
    handleCopy
  } = props;

  const { setError, clearError } = useError();

  const environment = useSelector(selectCurrentEnvironment);
  const allEnvironmentsFromStore = useSelector(selectAllEnvironments);
  const namespace = useSelector(selectCurrentNamespace);
  const namespacesFromStore = useSelector(selectNamespaces);
  const { data: environmentsData } = useListEnvironmentsQuery();
  const { data: namespacesData } = useListNamespacesQuery(
    {
      environmentKey: environment.key
    },
    { skip: !environment.key }
  );

  const environments = useMemo(
    () =>
      (environmentsData?.environments ?? allEnvironmentsFromStore).filter(
        (candidate) =>
          !candidate.configuration?.base || candidate.key === environment.key
      ),
    [allEnvironmentsFromStore, environment.key, environmentsData?.environments]
  );
  const namespaces = namespacesData?.items ?? namespacesFromStore;

  const environmentOptions = useMemo(
    () => environments.map(toSelectableEnvironment),
    [environments]
  );

  const hasAlternativeNamespace = useMemo(
    () => namespaces.some((candidate) => candidate.key !== namespace.key),
    [namespaces, namespace.key]
  );

  const [selectedEnvironment, setSelectedEnvironment] =
    useState<SelectableEnvironment>();
  const [selectedNamespace, setSelectedNamespace] =
    useState<SelectableNamespace>();
  const [copyReferencedSegments, setCopyReferencedSegments] = useState(false);
  const [isCopying, setIsCopying] = useState(false);
  const isCopyingRef = useRef(false);
  const shouldLoadRemoteNamespaces =
    open &&
    !!selectedEnvironment?.key &&
    selectedEnvironment.key !== environment.key;
  const {
    data: remoteNamespacesData,
    error: remoteNamespacesError,
    isFetching: remoteNamespacesLoading,
    isError: remoteNamespacesIsError,
    refetch: refetchRemoteNamespaces
  } = useListNamespacesQuery(
    {
      environmentKey: selectedEnvironment?.key || ''
    },
    { skip: !shouldLoadRemoteNamespaces }
  );
  const remoteNamespaces = useMemo(
    () => remoteNamespacesData?.items ?? [],
    [remoteNamespacesData?.items]
  );
  const namespacesLoading =
    shouldLoadRemoteNamespaces && remoteNamespacesLoading;
  const remoteNamespacesLoaded =
    shouldLoadRemoteNamespaces && remoteNamespacesData !== undefined;
  const remoteNamespacesLoadError =
    shouldLoadRemoteNamespaces && remoteNamespacesIsError
      ? getErrorMessage(remoteNamespacesError)
      : undefined;

  useEffect(() => {
    if (open) {
      return;
    }

    setSelectedEnvironment(undefined);
    setSelectedNamespace(undefined);
    setCopyReferencedSegments(false);
  }, [open]);

  useEffect(() => {
    if (!open || environmentOptions.length === 0) {
      return;
    }

    const initialEnvironmentKey = hasAlternativeNamespace
      ? environment.key
      : environmentOptions.find(
          (candidate) => candidate.key !== environment.key
        )?.key || environment.key;

    setSelectedEnvironment((current) => {
      if (
        current &&
        environmentOptions.some((candidate) => candidate.key === current.key)
      ) {
        return current;
      }

      return (
        environmentOptions.find(
          (candidate) => candidate.key === initialEnvironmentKey
        ) || environmentOptions[0]
      );
    });
  }, [open, environment.key, environmentOptions, hasAlternativeNamespace]);

  const namespaceOptions = useMemo(() => {
    const availableNamespaces =
      selectedEnvironment?.key === environment.key
        ? namespaces
        : remoteNamespaces;

    return availableNamespaces
      .filter((candidate) => {
        if (selectedEnvironment?.key !== environment.key) {
          return true;
        }

        return candidate.key !== namespace.key;
      })
      .map(toSelectableNamespace);
  }, [
    environment.key,
    namespace.key,
    namespaces,
    remoteNamespaces,
    selectedEnvironment?.key
  ]);

  useEffect(() => {
    if (!open) {
      return;
    }

    if (namespaceOptions.length === 0) {
      if (selectedNamespace) {
        setSelectedNamespace(undefined);
      }
      return;
    }

    const next =
      (selectedNamespace
        ? namespaceOptions.find(
            (candidate) => candidate.key === selectedNamespace.key
          )
        : undefined) || namespaceOptions[0];

    if (selectedNamespace?.key !== next.key) {
      setSelectedNamespace(next);
    }
  }, [open, namespaceOptions, selectedNamespace]);

  const handleSubmit = () => {
    if (!selectedEnvironment || !selectedNamespace) {
      return Promise.resolve();
    }

    return handleCopy({
      environmentKey: selectedEnvironment.key,
      namespaceKey: selectedNamespace.key,
      copyReferencedSegments:
        !!referencedSegmentKeys?.length && copyReferencedSegments
    });
  };

  const handleCopyClick = async () => {
    if (isCopyingRef.current) {
      return;
    }

    isCopyingRef.current = true;
    setIsCopying(true);
    try {
      await handleSubmit();
      clearError();
      if (onSuccess) {
        onSuccess();
      }
      setOpen(false);
    } catch (err) {
      setError(err);
    } finally {
      isCopyingRef.current = false;
      setIsCopying(false);
    }
  };

  const isCopyDisabled =
    !selectedEnvironment ||
    !selectedNamespace ||
    namespacesLoading ||
    !!remoteNamespacesLoadError ||
    isCopying;
  const showEmptyNamespaces =
    !namespacesLoading &&
    !remoteNamespacesLoadError &&
    namespaceOptions.length === 0 &&
    (selectedEnvironment?.key === environment.key || remoteNamespacesLoaded);

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Copy {panelType}</DialogTitle>
          <DialogDescription>{panelMessage}</DialogDescription>
        </DialogHeader>
        <div className="my-2 space-y-4">
          <div className="space-y-2">
            <div id="copyToEnvironment-label" className="text-sm font-medium">
              Environment
            </div>
            <Listbox<SelectableEnvironment>
              id="copyToEnvironment"
              name="environmentKey"
              ariaLabelledBy="copyToEnvironment-label"
              values={environmentOptions}
              selected={selectedEnvironment}
              setSelected={setSelectedEnvironment}
            />
          </div>
          <div className="space-y-2">
            <div id="copyToNamespace-label" className="text-sm font-medium">
              Namespace
            </div>
            <Listbox<SelectableNamespace>
              id="copyToNamespace"
              name="namespaceKey"
              ariaLabelledBy="copyToNamespace-label"
              values={namespaceOptions}
              selected={selectedNamespace}
              setSelected={setSelectedNamespace}
              disabled={
                namespacesLoading ||
                !!remoteNamespacesLoadError ||
                namespaceOptions.length === 0
              }
            />
            {remoteNamespacesLoadError && (
              <div className="space-y-2 rounded-md border border-destructive/30 bg-destructive/10 p-3">
                <p className="text-sm text-destructive">
                  {remoteNamespacesLoadError}
                </p>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={namespacesLoading}
                  onClick={() => refetchRemoteNamespaces()}
                >
                  Retry
                </Button>
              </div>
            )}
            {showEmptyNamespaces && (
              <p className="text-sm text-muted-foreground">
                No namespaces are available in the selected environment.
              </p>
            )}
          </div>
          {!!referencedSegmentKeys?.length && (
            <div className="flex items-start">
              <input
                type="checkbox"
                id="copyReferencedSegments"
                name="copyReferencedSegments"
                className="border mr-2 mt-0.5 rounded checked:bg-brand accent-brand focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-[1px] focus:ring-2 focus:ring-brand focus:border-brand transition disabled:opacity-80 disabled:cursor-not-allowed"
                checked={copyReferencedSegments}
                onChange={(event) =>
                  setCopyReferencedSegments(event.target.checked)
                }
              />
              <label
                htmlFor="copyReferencedSegments"
                className="text-sm select-none cursor-pointer"
              >
                Also copy referenced segments (
                {referencedSegmentKeys.join(', ')})
                <span className="block text-muted-foreground">
                  Rules and rollouts are copied with the flag. Segments that do
                  not already exist in the destination will be copied too.
                </span>
              </label>
            </div>
          )}
        </div>
        <DialogFooter>
          <DialogClose>Cancel</DialogClose>
          <Button
            variant="primary"
            type="button"
            disabled={isCopyDisabled}
            onClick={handleCopyClick}
          >
            Copy
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
