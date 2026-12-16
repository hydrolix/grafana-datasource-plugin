import { Icon, Spinner, Tooltip, useTheme2 } from "@grafana/ui";
import React, { useMemo } from "react";
import { css } from "@emotion/css";
import {
  CostTier,
  EstimateState,
  ValidationResult,
  ValidationState,
} from "../types";
import { estimateText } from "./scanEstimate";
import allLabels from "../labels";

export function toValidationState(result: ValidationResult): ValidationState {
  if (result.skipped) {
    return { status: "idle" };
  }
  if (result.error) {
    return { status: "error", message: result.error };
  }
  if (result.warning) {
    return result.unfilteredPrimaryKey
      ? {
          status: "warning",
          message: result.warning,
          unfilteredPrimaryKey: true,
        }
      : { status: "warning", message: result.warning };
  }
  return { status: "valid" };
}

interface Props {
  state: ValidationState;
  estimate?: EstimateState;
}

export function ValidationBar({ state, estimate }: Props) {
  const theme = useTheme2();
  const styles = useMemo(() => {
    return {
      // Rendered even when idle, so the layout doesn't jump.
      container: css`
        border: 1px solid ${theme.colors.border.medium};
        border-top: none;
        padding: ${theme.spacing(0.5, 0.5, 0.5, 0.5)};
        min-height: 28px;
        display: flex;
        flex-grow: 1;
        justify-content: space-between;
        font-size: ${theme.typography.bodySmall.fontSize};
      `,
      warning: css`
        color: ${theme.colors.warning.text};
        font-size: ${theme.typography.bodySmall.fontSize};
        font-family: ${theme.typography.fontFamilyMonospace};
      `,
      error: css`
        color: ${theme.colors.error.text};
        font-size: ${theme.typography.bodySmall.fontSize};
        font-family: ${theme.typography.fontFamilyMonospace};
        white-space: pre-wrap;
        word-break: break-word;
      `,
      valid: css`
        color: ${theme.colors.success.text};
      `,
      info: css`
        color: ${theme.colors.text.secondary};
      `,
      cheap: css`
        color: ${theme.colors.success.text};
      `,
      risky: css`
        color: ${theme.colors.warning.text};
      `,
      expensive: css`
        color: ${theme.colors.error.text};
      `,
    };
  }, [theme]);

  return (
    <div className={styles.container} data-testid="query-validation-bar">
      {state.status === "validating" && (
        <div className={styles.info}>
          <Spinner inline={true} size={12} /> Validating query...
        </div>
      )}
      {state.status === "valid" && (
        <div className={styles.valid}>
          <Icon name="check" /> Query is valid
        </div>
      )}
      {state.status === "error" && (
        <div className={styles.error}>
          <Icon name="exclamation-circle" /> {state.message}
        </div>
      )}
      {state.status === "warning" && (
        <div className={styles.warning}>
          <Icon name="exclamation-triangle" /> {state.message}
        </div>
      )}
      {estimate && <ScanEstimate estimate={estimate} styles={styles} />}
    </div>
  );
}

interface ScanEstimateProps {
  estimate: EstimateState;
  styles: Record<"info" | CostTier, string>;
}

function ScanEstimate({ estimate, styles }: ScanEstimateProps) {
  const labels = allLabels.scanEstimate;
  const testId = "query-scan-estimate";
  switch (estimate.status) {
    case "estimating":
      return (
        <div className={styles.info} data-testid={testId}>
          {labels.estimating}
        </div>
      );
    case "unavailable":
      return (
        <div data-testid={testId}>
          <Tooltip content={estimate.reason}>
            <span className={styles.info}>{labels.unavailable}</span>
          </Tooltip>
        </div>
      );
    case "ready": {
      const { result } = estimate;
      return (
        <div data-testid={testId}>
          <Tooltip content={labels.tooltip}>
            <span className={result.tier ? styles[result.tier] : styles.info}>
              {estimateText(result)}
            </span>
          </Tooltip>
          {!!result.maxPartitions && (
            <span className={styles.expensive}>
              {` · ${labels.exceeds} ${result.maxPartitions}`}
            </span>
          )}
        </div>
      );
    }
    default:
      return null;
  }
}
