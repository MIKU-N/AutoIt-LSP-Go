'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const vscode = require('vscode');

const EXTENSION_ID = 'MIKU-N.autoit-lsp-go';

function sleep(ms) {
  return new Promise(resolve => setTimeout(resolve, ms));
}

async function waitFor(description, checkFn, timeoutMs = 20000, intervalMs = 200) {
  const deadline = Date.now() + timeoutMs;
  let lastError;
  let lastResult;
  while (Date.now() < deadline) {
    try {
      const result = await checkFn();
      lastResult = result;
      if (result) {
        return result;
      }
    } catch (err) {
      lastError = err;
    }
    await sleep(intervalMs);
  }
  const detail = lastError
    ? `last error: ${lastError.message}`
    : `last value: ${JSON.stringify(lastResult)}`;
  throw new Error(`Timed out after ${timeoutMs}ms waiting for ${description} (${detail})`);
}

function normalizePath(p) {
  const resolved = path.resolve(p);
  return process.platform === 'win32' ? resolved.toLowerCase() : resolved;
}

function sameFile(uriA, uriB) {
  return normalizePath(uriA.fsPath) === normalizePath(uriB.fsPath);
}

function findPos(doc, needle, offsetWithinNeedle = 0) {
  const text = doc.getText();
  const idx = text.indexOf(needle);
  assert.notStrictEqual(idx, -1, `Needle not found in ${doc.fileName}: ${JSON.stringify(needle)}`);
  return doc.positionAt(idx + offsetWithinNeedle);
}

function hoverToText(hovers) {
  if (!Array.isArray(hovers)) {
    return '';
  }
  return hovers
    .flatMap(h => (Array.isArray(h.contents) ? h.contents : [h.contents]))
    .map(part => {
      if (typeof part === 'string') {
        return part;
      }
      if (part && typeof part.value === 'string') {
        return part.value;
      }
      return '';
    })
    .join('\n');
}

function extractLocations(raw) {
  if (!Array.isArray(raw)) {
    return [];
  }
  return raw
    .map(item => {
      if (!item) {
        return null;
      }
      if (item.uri && item.range) {
        return { uri: item.uri, range: item.range };
      }
      if (item.targetUri) {
        return {
          uri: item.targetUri,
          range: item.targetSelectionRange || item.targetRange,
        };
      }
      return null;
    })
    .filter(Boolean);
}

function completionLabel(item) {
  if (!item) {
    return '';
  }
  return typeof item.label === 'string' ? item.label : item.label.label;
}

function flattenSymbols(symbols) {
  const out = [];
  if (!Array.isArray(symbols)) {
    return out;
  }
  for (const sym of symbols) {
    out.push(sym);
    if (Array.isArray(sym.children) && sym.children.length > 0) {
      out.push(...flattenSymbols(sym.children));
    }
  }
  return out;
}

async function run() {
  console.log('[e2e] Starting AutoIt LSP (Go) real VS Code VSIX E2E suite...');

  // 0. Verify extension is loaded from the installed VSIX directory (NOT repo source!).
  const ext = vscode.extensions.getExtension(EXTENSION_ID);
  assert.ok(ext, `Extension ${EXTENSION_ID} must be installed in VS Code`);

  const expectedExtRoot = process.env.AUTOIT_E2E_EXTENSIONS_DIR;
  assert.ok(expectedExtRoot, 'AUTOIT_E2E_EXTENSIONS_DIR env var must be set');
  const normExtPath = normalizePath(ext.extensionPath);
  const normExpectedRoot = normalizePath(expectedExtRoot);
  assert.ok(
    normExtPath.startsWith(normExpectedRoot + path.sep) || normExtPath === normExpectedRoot,
    `Expected extensionPath (${ext.extensionPath}) to be inside VSIX install dir (${expectedExtRoot})`,
  );
  console.log(`[e2e] PASS: Extension loaded from VSIX install dir: ${ext.extensionPath}`);

  const workspaceDir =
    process.env.AUTOIT_E2E_WORKSPACE_DIR || vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  assert.ok(workspaceDir, 'Test workspace directory must be open');

  const mainUri = vscode.Uri.file(path.join(workspaceDir, 'main.au3'));
  const mathUri = vscode.Uri.file(path.join(workspaceDir, 'lib', 'math.au3'));
  const siblingUri = vscode.Uri.file(path.join(workspaceDir, 'lib', 'sibling.au3'));

  // Open main.au3 and lib/sibling.au3 to activate the extension and sync documents to Go LSP.
  const mainDoc = await vscode.workspace.openTextDocument(mainUri);
  const mainEditor = await vscode.window.showTextDocument(mainDoc);
  const siblingDoc = await vscode.workspace.openTextDocument(siblingUri);
  const mathDoc = await vscode.workspace.openTextDocument(mathUri);

  assert.strictEqual(mainDoc.languageId, 'autoit', 'main.au3 must have languageId=autoit');
  assert.strictEqual(siblingDoc.languageId, 'autoit', 'sibling.au3 must have languageId=autoit');

  const msgBoxPos = findPos(mainDoc, 'MsgBox(0,', 2);

  // Wait up to 20s for activation + Go LSP server startup & initial hover response.
  try {
    await waitFor(
      'Go LSP server hover response for MsgBox',
      async () => {
        if (!ext.isActive) {
          return false;
        }
        const hovers = await vscode.commands.executeCommand(
          'vscode.executeHoverProvider',
          mainUri,
          msgBoxPos,
        );
        const text = hoverToText(hovers);
        return text.includes('MsgBox') ? text : false;
      },
      20000,
      250,
    );
  } catch (err) {
    console.error('[e2e] Activation/LSP readiness diagnostic dump:', {
      extensionId: ext.id,
      isActive: ext.isActive,
      extensionPath: ext.extensionPath,
      workspaceFolders: vscode.workspace.workspaceFolders?.map(f => f.uri.toString()),
      openDocs: vscode.workspace.textDocuments.map(d => ({
        uri: d.uri.toString(),
        lang: d.languageId,
      })),
      diagnostics: vscode.languages.getDiagnostics().map(([u, d]) => ({
        uri: u.toString(),
        count: d.length,
      })),
    });
    throw err;
  }
  console.log('[e2e] PASS: Extension activated and Go LSP server responded.');

  // 1. Hover: Builtin MsgBox + User UDF _AddNumbers (signature + Chinese DocComment)
  {
    const builtinHovers = await vscode.commands.executeCommand(
      'vscode.executeHoverProvider',
      mainUri,
      msgBoxPos,
    );
    const builtinText = hoverToText(builtinHovers);
    assert.ok(builtinText.includes('MsgBox'), `Expected MsgBox hover docs, got: ${builtinText}`);

    const udfHoverPos = findPos(mainDoc, '_AddNumbers($iA', 3);
    const udfHovers = await waitFor('UDF _AddNumbers hover', async () => {
      const res = await vscode.commands.executeCommand(
        'vscode.executeHoverProvider',
        mainUri,
        udfHoverPos,
      );
      const txt = hoverToText(res);
      return txt.includes('_AddNumbers') ? txt : false;
    });
    assert.ok(
      udfHovers.includes('Func _AddNumbers'),
      `Expected Func _AddNumbers signature in hover, got: ${udfHovers}`,
    );
    assert.ok(
      udfHovers.includes('计算两个数字之和'),
      `Expected Chinese DocComment in _AddNumbers hover, got: ${udfHovers}`,
    );
    console.log('[e2e] PASS (1/14): Hover for builtin MsgBox and user UDF _AddNumbers');
  }

  // 2. Completion: MsgBox, _ArrayDisplay (+auto-include), $GUI_EVENT_CLOSE (+auto-include), and $g_mConfig. Map keys
  {
    // Blank indented line inside _DemoMain before `Return $iSib`
    const blankCompPos = findPos(mainDoc, '    \n    Return $iSib'.replace(/\n/g, mainDoc.eol === vscode.EndOfLine.CRLF ? '\r\n' : '\n'), 4);
    const compList = await vscode.commands.executeCommand(
      'vscode.executeCompletionItemProvider',
      mainUri,
      blankCompPos,
    );
    assert.ok(compList && Array.isArray(compList.items), 'Expected CompletionList');

    const msgBoxItem = compList.items.find(item => completionLabel(item) === 'MsgBox');
    assert.ok(msgBoxItem, 'Expected MsgBox in general completions');

    const arrayDisplayItem = compList.items.find(
      item => completionLabel(item).toLowerCase() === '_arraydisplay',
    );
    assert.ok(arrayDisplayItem, 'Expected _ArrayDisplay in general completions');
    assert.ok(
      Array.isArray(arrayDisplayItem.additionalTextEdits) &&
        arrayDisplayItem.additionalTextEdits.length > 0,
      'Expected _ArrayDisplay to include additionalTextEdits for auto-inserting #include',
    );
    const insertedIncludeText = arrayDisplayItem.additionalTextEdits
      .map(e => e.newText)
      .join('\n');
    assert.ok(
      /#include\s+<Array\.au3>/i.test(insertedIncludeText),
      `Expected #include <Array.au3> in additionalTextEdits, got: ${insertedIncludeText}`,
    );

    // Official global constant completion ($GUI_EVENT_CLOSE with auto-insert #include <GUIConstantsEx.au3>)
    const constCompList = await vscode.commands.executeCommand(
      'vscode.executeCompletionItemProvider',
      mainUri,
      blankCompPos,
      '$',
    );
    assert.ok(
      constCompList && Array.isArray(constCompList.items),
      'Expected $ variable/constant CompletionList',
    );
    const guiCloseItem = constCompList.items.find(
      item => completionLabel(item).toLowerCase() === '$gui_event_close',
    );
    assert.ok(guiCloseItem, 'Expected $GUI_EVENT_CLOSE in $ completions');
    assert.ok(
      Array.isArray(guiCloseItem.additionalTextEdits) &&
        guiCloseItem.additionalTextEdits.length > 0,
      'Expected $GUI_EVENT_CLOSE to include additionalTextEdits for auto-inserting #include',
    );
    const guiCloseIncludeText = guiCloseItem.additionalTextEdits
      .map(e => e.newText)
      .join('\n');
    assert.ok(
      /#include\s+<GUIConstantsEx\.au3>/i.test(guiCloseIncludeText),
      `Expected #include <GUIConstantsEx.au3> in additionalTextEdits, got: ${guiCloseIncludeText}`,
    );

    // Map key completion right after `$g_mConfig.` in `Local $sHost = $g_mConfig.host`
    const mapDotPos = findPos(mainDoc, '$g_mConfig.host', '$g_mConfig.'.length);
    const mapCompList = await vscode.commands.executeCommand(
      'vscode.executeCompletionItemProvider',
      mainUri,
      mapDotPos,
      '.',
    );
    assert.ok(mapCompList && Array.isArray(mapCompList.items), 'Expected Map CompletionList');
    const mapLabels = mapCompList.items.map(completionLabel);
    assert.ok(mapLabels.includes('host'), `Expected Map key "host", got: [${mapLabels.join(', ')}]`);
    assert.ok(mapLabels.includes('port'), `Expected Map key "port", got: [${mapLabels.join(', ')}]`);
    console.log('[e2e] PASS (2/14): Completion for MsgBox, _ArrayDisplay (+auto-include), $GUI_EVENT_CLOSE (+auto-include), and $g_mConfig. Map keys');
  }

  // 3. SignatureHelp: MsgBox( and user UDF across `_` line continuation
  {
    const msgBoxArg2Pos = findPos(mainDoc, 'MsgBox(0, "标题"', 'MsgBox(0, '.length);
    const sigBuiltin = await vscode.commands.executeCommand(
      'vscode.executeSignatureHelpProvider',
      mainUri,
      msgBoxArg2Pos,
      ',',
    );
    assert.ok(
      sigBuiltin && sigBuiltin.signatures.length > 0,
      'Expected SignatureHelp for MsgBox',
    );
    assert.ok(
      sigBuiltin.signatures[0].label.includes('MsgBox'),
      `Expected MsgBox signature label, got: ${sigBuiltin.signatures[0].label}`,
    );
    assert.strictEqual(
      sigBuiltin.activeParameter,
      1,
      `Expected activeParameter=1 for 2nd arg of MsgBox, got: ${sigBuiltin.activeParameter}`,
    );

    // Cursor right before `$iB` on the continued line of `_AddNumbers($iA, _ ; 续行测试\r\n        $iB)`
    const continuedArgPos = findPos(mainDoc, '        $iB)', '        '.length);
    const sigContinued = await vscode.commands.executeCommand(
      'vscode.executeSignatureHelpProvider',
      mainUri,
      continuedArgPos,
    );
    assert.ok(
      sigContinued && sigContinued.signatures.length > 0,
      'Expected SignatureHelp for _AddNumbers across line continuation',
    );
    assert.ok(
      sigContinued.signatures[0].label.includes('_AddNumbers'),
      `Expected _AddNumbers signature label, got: ${sigContinued.signatures[0].label}`,
    );
    assert.strictEqual(
      sigContinued.activeParameter,
      1,
      `Expected activeParameter=1 across _ continuation, got: ${sigContinued.activeParameter}`,
    );
    console.log('[e2e] PASS (3/14): SignatureHelp for MsgBox and _-continued _AddNumbers call');
  }

  // 4. Go to Definition: same-file, #include path, downward include, sibling cross-file, and native builtin virtual stub
  {
    const localHelperDeclLine = findPos(mainDoc, 'Func _LocalHelper').line;
    const addNumbersDeclLine = findPos(mathDoc, 'Func _AddNumbers').line;

    // 4a. Same-file function
    const localHelperCallPos = findPos(mainDoc, '_LocalHelper(1, 2)', 3);
    const sameFileDefs = extractLocations(
      await vscode.commands.executeCommand(
        'vscode.executeDefinitionProvider',
        mainUri,
        localHelperCallPos,
      ),
    );
    assert.ok(
      sameFileDefs.some(loc => sameFile(loc.uri, mainUri) && loc.range.start.line === localHelperDeclLine),
      `Expected same-file definition of _LocalHelper at line ${localHelperDeclLine}, got: ${JSON.stringify(sameFileDefs)}`,
    );

    // 4b. #include "lib\math.au3" path jump
    const includePathPos = findPos(mainDoc, '#include "lib\\math.au3"', '#include "lib\\'.length);
    const includeDefs = extractLocations(
      await vscode.commands.executeCommand(
        'vscode.executeDefinitionProvider',
        mainUri,
        includePathPos,
      ),
    );
    assert.ok(
      includeDefs.some(loc => sameFile(loc.uri, mathUri) && loc.range.start.line === 0),
      `Expected #include jump to lib/math.au3:0, got: ${JSON.stringify(includeDefs)}`,
    );

    // 4c. Downward #include function (_AddNumbers from main.au3 -> lib/math.au3)
    const downwardCallPos = findPos(mainDoc, '_AddNumbers($iA', 3);
    const downwardDefs = extractLocations(
      await vscode.commands.executeCommand(
        'vscode.executeDefinitionProvider',
        mainUri,
        downwardCallPos,
      ),
    );
    assert.ok(
      downwardDefs.some(loc => sameFile(loc.uri, mathUri) && loc.range.start.line === addNumbersDeclLine),
      `Expected downward definition to lib/math.au3:${addNumbersDeclLine}, got: ${JSON.stringify(downwardDefs)}`,
    );

    // 4d. Sibling module cross-file jump (_AddNumbers in lib/sibling.au3 -> lib/math.au3)
    const siblingCallPos = findPos(siblingDoc, '_AddNumbers($iVal', 3);
    const siblingDefs = await waitFor('sibling cross-file definition', async () => {
      const locs = extractLocations(
        await vscode.commands.executeCommand(
          'vscode.executeDefinitionProvider',
          siblingUri,
          siblingCallPos,
        ),
      );
      return locs.some(loc => sameFile(loc.uri, mathUri) && loc.range.start.line === addNumbersDeclLine)
        ? locs
        : false;
    });
    assert.ok(siblingDefs.length > 0, 'Expected sibling cross-file definition');

    // 4e. Native built-in function (MsgBox -> autoit-builtin:///builtins.au3 read-only stub)
    const builtinDefs = extractLocations(
      await vscode.commands.executeCommand(
        'vscode.executeDefinitionProvider',
        mainUri,
        msgBoxPos,
      ),
    );
    const builtinLoc = builtinDefs.find(loc => loc.uri.scheme === 'autoit-builtin');
    assert.ok(
      builtinLoc,
      `Expected native MsgBox definition with autoit-builtin: URI, got: ${JSON.stringify(builtinDefs)}`,
    );
    assert.ok(
      builtinLoc.uri.path.toLowerCase().endsWith('/builtins.au3'),
      `Expected autoit-builtin:///builtins.au3 URI, got: ${builtinLoc.uri.toString()}`,
    );
    const builtinStubDoc = await vscode.workspace.openTextDocument(builtinLoc.uri);
    assert.strictEqual(
      builtinStubDoc.languageId,
      'autoit',
      `Expected autoit-builtin stub to have languageId=autoit, got: ${builtinStubDoc.languageId}`,
    );
    const stubTargetLine = builtinStubDoc.lineAt(builtinLoc.range.start.line).text;
    assert.ok(
      /\bFunc\s+MsgBox\s*\(/i.test(stubTargetLine),
      `Expected Func MsgBox(...) declaration at ${builtinLoc.uri.toString()}:${builtinLoc.range.start.line}, got: ${JSON.stringify(stubTargetLine)}`,
    );
    assert.strictEqual(
      vscode.languages.getDiagnostics(builtinLoc.uri).length,
      0,
      'Expected zero diagnostics on read-only autoit-builtin virtual document',
    );
    console.log('[e2e] PASS (4/14): Go to Definition (same-file, #include path, downward, sibling cross-file, native MsgBox virtual stub)');
  }

  // 5. DocumentLink: clickable #include links
  {
    const links = await vscode.commands.executeCommand(
      'vscode.executeLinkProvider',
      mainUri,
    );
    assert.ok(Array.isArray(links) && links.length >= 2, `Expected >=2 DocumentLinks, got: ${links?.length}`);
    assert.ok(
      links.some(l => l.target && sameFile(l.target, mathUri)),
      'Expected DocumentLink targeting lib/math.au3',
    );
    assert.ok(
      links.some(l => l.target && sameFile(l.target, siblingUri)),
      'Expected DocumentLink targeting lib/sibling.au3',
    );
    console.log('[e2e] PASS (5/14): DocumentLink for #include statements');
  }

  // 6. DocumentSymbol & WorkspaceSymbol
  {
    const docSymbols = await vscode.commands.executeCommand(
      'vscode.executeDocumentSymbolProvider',
      mainUri,
    );
    const flat = flattenSymbols(docSymbols);
    const names = flat.map(s => s.name);
    assert.ok(names.includes('_LocalHelper'), `Missing _LocalHelper in DocumentSymbols: ${names}`);
    assert.ok(names.includes('_DemoMain'), `Missing _DemoMain in DocumentSymbols: ${names}`);
    assert.ok(names.includes('$g_mConfig'), `Missing $g_mConfig in DocumentSymbols: ${names}`);
    assert.ok(
      names.some(n => n.includes('主逻辑区域')),
      `Missing #Region symbol in DocumentSymbols: ${names}`,
    );

    const wsSymbols = await waitFor('WorkspaceSymbol _AddNumbers', async () => {
      const syms = await vscode.commands.executeCommand(
        'vscode.executeWorkspaceSymbolProvider',
        '_AddNumbers',
      );
      if (!Array.isArray(syms)) {
        return false;
      }
      return syms.some(
        s => s.name === '_AddNumbers' && s.location && sameFile(s.location.uri, mathUri),
      )
        ? syms
        : false;
    });
    assert.ok(wsSymbols.length > 0, 'Expected WorkspaceSymbol result for _AddNumbers');
    console.log('[e2e] PASS (6/14): DocumentSymbol & WorkspaceSymbol');
  }

  // 7. References: cross-file references to _AddNumbers (math.au3 + main.au3 + sibling.au3)
  {
    const addNumbersCallPos = findPos(mainDoc, '_AddNumbers($iA', 3);
    const refs = await waitFor('cross-file references for _AddNumbers', async () => {
      const locs = extractLocations(
        await vscode.commands.executeCommand(
          'vscode.executeReferenceProvider',
          mainUri,
          addNumbersCallPos,
        ),
      );
      const hasMath = locs.some(l => sameFile(l.uri, mathUri));
      const hasMain = locs.some(l => sameFile(l.uri, mainUri));
      const hasSibling = locs.some(l => sameFile(l.uri, siblingUri));
      return hasMath && hasMain && hasSibling ? locs : false;
    });
    assert.ok(refs.length >= 3, `Expected >=3 cross-file references, got ${refs.length}`);
    console.log(`[e2e] PASS (7/14): Cross-file References (${refs.length} hits across math.au3, main.au3, sibling.au3)`);
  }

  // 8. FoldingRange
  {
    const folds = await vscode.commands.executeCommand(
      'vscode.executeFoldingRangeProvider',
      mainUri,
    );
    assert.ok(Array.isArray(folds) && folds.length >= 4, `Expected >=4 folding ranges, got: ${folds?.length}`);
    assert.ok(
      folds.some(f => f.kind === vscode.FoldingRangeKind.Region),
      'Expected Region folding range for #Region..#EndRegion',
    );
    assert.ok(
      folds.some(f => f.kind === vscode.FoldingRangeKind.Comment),
      'Expected Comment folding range for #cs..#ce',
    );
    console.log(`[e2e] PASS (8/14): FoldingRange (${folds.length} ranges including Region & Comment)`);
  }

  // 9. Rename
  {
    const localHelperCallPos = findPos(mainDoc, '_LocalHelper(1, 2)', 3);
    const renameEdit = await vscode.commands.executeCommand(
      'vscode.executeDocumentRenameProvider',
      mainUri,
      localHelperCallPos,
      '_LocalHelperRenamed',
    );
    assert.ok(renameEdit, 'Expected WorkspaceEdit from executeDocumentRenameProvider');
    const entries = renameEdit.entries();
    const mainEntry = entries.find(([u]) => sameFile(u, mainUri));
    assert.ok(mainEntry, 'Expected Rename edits targeting main.au3');
    const edits = mainEntry[1];
    assert.ok(edits.length >= 2, `Expected >=2 edits (decl + call), got ${edits.length}`);
    assert.ok(
      edits.every(e => e.newText === '_LocalHelperRenamed'),
      'All rename edits must use _LocalHelperRenamed',
    );
    console.log(`[e2e] PASS (9/14): Rename (${edits.length} edits produced for _LocalHelper)`);
  }

  // 10. Quick Fix (CodeAction): Add #include <...> for unincluded official constant & UDF
  {
    const originalText = mainDoc.getText();
    const eolStr = mainDoc.eol === vscode.EndOfLine.CRLF ? '\r\n' : '\n';
    const blankLineTarget = `    ${eolStr}    Return $iSib`;
    const blankLineStart = findPos(mainDoc, blankLineTarget, 0);
    const blankLineEnd = findPos(mainDoc, blankLineTarget, 4);
    const snippet = [
      '    Local $iGuiEvt = $GUI_EVENT_CLOSE',
      '    _ArrayDisplay($g_mConfig)',
    ].join(eolStr);

    try {
      const inserted = await mainEditor.edit(editBuilder => {
        editBuilder.replace(new vscode.Range(blankLineStart, blankLineEnd), snippet);
      });
      assert.ok(inserted, 'Failed to insert unincluded official constant/UDF snippet into main.au3');

      // 10a. Quick Fix on unincluded official constant $GUI_EVENT_CLOSE
      const constStart = findPos(mainDoc, '$GUI_EVENT_CLOSE', 0);
      const constEnd = findPos(mainDoc, '$GUI_EVENT_CLOSE', '$GUI_EVENT_CLOSE'.length);
      const constRange = new vscode.Range(constStart, constEnd);

      const constFix = await waitFor(
        'Quick Fix Add #include <GUIConstantsEx.au3> for $GUI_EVENT_CLOSE',
        async () => {
          const actions = await vscode.commands.executeCommand(
            'vscode.executeCodeActionProvider',
            mainUri,
            constRange,
            vscode.CodeActionKind.QuickFix.value,
          );
          if (!Array.isArray(actions)) {
            return false;
          }
          return (
            actions.find(
              action =>
                action &&
                typeof action.title === 'string' &&
                /Add\s+#include\s+<GUIConstantsEx\.au3>/i.test(action.title),
            ) || false
          );
        },
        12000,
        200,
      );
      assert.ok(
        constFix.kind && constFix.kind.value.startsWith(vscode.CodeActionKind.QuickFix.value),
        `Expected quickfix CodeAction kind for $GUI_EVENT_CLOSE, got: ${constFix.kind?.value}`,
      );
      assert.ok(constFix.edit, 'Expected WorkspaceEdit on $GUI_EVENT_CLOSE Quick Fix');
      const constMainEntry = constFix.edit.entries().find(([u]) => sameFile(u, mainUri));
      assert.ok(constMainEntry, 'Expected $GUI_EVENT_CLOSE Quick Fix edit targeting main.au3');
      const constEditText = constMainEntry[1].map(e => e.newText).join('\n');
      assert.ok(
        /#include\s+<GUIConstantsEx\.au3>/i.test(constEditText),
        `Expected #include <GUIConstantsEx.au3> in Quick Fix edit, got: ${constEditText}`,
      );

      // 10b. Quick Fix on unincluded official UDF _ArrayDisplay
      const udfStart = findPos(mainDoc, '_ArrayDisplay($g_mConfig)', 0);
      const udfEnd = findPos(mainDoc, '_ArrayDisplay($g_mConfig)', '_ArrayDisplay'.length);
      const udfRange = new vscode.Range(udfStart, udfEnd);

      const udfFix = await waitFor(
        'Quick Fix Add #include <Array.au3> for _ArrayDisplay',
        async () => {
          const actions = await vscode.commands.executeCommand(
            'vscode.executeCodeActionProvider',
            mainUri,
            udfRange,
            vscode.CodeActionKind.QuickFix.value,
          );
          if (!Array.isArray(actions)) {
            return false;
          }
          return (
            actions.find(
              action =>
                action &&
                typeof action.title === 'string' &&
                /Add\s+#include\s+<Array\.au3>/i.test(action.title),
            ) || false
          );
        },
        12000,
        200,
      );
      assert.ok(
        udfFix.kind && udfFix.kind.value.startsWith(vscode.CodeActionKind.QuickFix.value),
        `Expected quickfix CodeAction kind for _ArrayDisplay, got: ${udfFix.kind?.value}`,
      );
      assert.ok(udfFix.edit, 'Expected WorkspaceEdit on _ArrayDisplay Quick Fix');
      const udfMainEntry = udfFix.edit.entries().find(([u]) => sameFile(u, mainUri));
      assert.ok(udfMainEntry, 'Expected _ArrayDisplay Quick Fix edit targeting main.au3');
      const udfEditText = udfMainEntry[1].map(e => e.newText).join('\n');
      assert.ok(
        /#include\s+<Array\.au3>/i.test(udfEditText),
        `Expected #include <Array.au3> in Quick Fix edit, got: ${udfEditText}`,
      );
    } finally {
      const fullRange = new vscode.Range(
        mainDoc.positionAt(0),
        mainDoc.positionAt(mainDoc.getText().length),
      );
      const reverted = await mainEditor.edit(editBuilder => {
        editBuilder.replace(fullRange, originalText);
      });
      assert.ok(reverted, 'Failed to revert main.au3 after Quick Fix test');
      await mainDoc.save();
    }
    console.log('[e2e] PASS (10/14): Quick Fix offered Add #include <GUIConstantsEx.au3> and Add #include <Array.au3>');
  }

  // 11. Real-time Diagnostics on Edit (insert unclosed Func -> diagnostic appears -> revert -> clears to 0)
  {
    const originalText = mainDoc.getText();
    const eolStr = mainDoc.eol === vscode.EndOfLine.CRLF ? '\r\n' : '\n';

    const brokenSuffix = `${eolStr}Func _BrokenUnclosed()${eolStr}    Local $iTmp = 1${eolStr}`;
    const endPos = mainDoc.positionAt(originalText.length);
    const inserted = await mainEditor.edit(editBuilder => {
      editBuilder.insert(endPos, brokenSuffix);
    });
    assert.ok(inserted, 'Failed to insert unclosed Func into main.au3');

    const badDiags = await waitFor(
      'real-time diagnostic for unclosed Func',
      () => {
        const diags = vscode.languages.getDiagnostics(mainUri);
        const matching = diags.filter(d => /unclosed|func|endfunc/i.test(d.message));
        return matching.length > 0 ? matching : false;
      },
      12000,
      150,
    );
    assert.ok(badDiags.length > 0, 'Expected unclosed Func diagnostic');

    // Revert document back to clean state
    const fullRange = new vscode.Range(
      mainDoc.positionAt(0),
      mainDoc.positionAt(mainDoc.getText().length),
    );
    const reverted = await mainEditor.edit(editBuilder => {
      editBuilder.replace(fullRange, originalText);
    });
    assert.ok(reverted, 'Failed to revert main.au3');
    await mainDoc.save();

    await waitFor(
      'diagnostics to clear to 0 after revert',
      () => {
        const diags = vscode.languages.getDiagnostics(mainUri);
        return diags.length === 0;
      },
      12000,
      150,
    );
    console.log(`[e2e] PASS (11/14): Live Diagnostics reported "${badDiags[0].message}" and cleared cleanly on revert`);
  }

  // 12. Restart Server command + verify Hover still works afterwards
  {
    await vscode.commands.executeCommand('autoit.restartServer');
    const postRestartHover = await waitFor(
      'post-restart MsgBox hover',
      async () => {
        const hovers = await vscode.commands.executeCommand(
          'vscode.executeHoverProvider',
          mainUri,
          msgBoxPos,
        );
        const text = hoverToText(hovers);
        return text.includes('MsgBox') ? text : false;
      },
      15000,
      250,
    );
    assert.ok(postRestartHover.includes('MsgBox'), 'Expected MsgBox hover after autoit.restartServer');
    console.log('[e2e] PASS (12/14): autoit.restartServer succeeded and Hover remained healthy');
  }

  // 13. Debugger contribution, debug/breakpoint commands, settings, and breakpoint API registration
  {
    const registeredCommands = await vscode.commands.getCommands(true);
    const expectedDebugCommands = [
      'autoit.debugScript',
      'autoit.debugFunction',
      'autoit.toggleFunctionBreakpoint',
      'autoit.toggleBreakpoint',
      'autoit.addConditionalBreakpoint',
    ];
    for (const cmd of expectedDebugCommands) {
      assert.ok(
        registeredCommands.includes(cmd),
        `Expected ${cmd} command to be registered`,
      );
    }

    const contributes = ext.packageJSON && ext.packageJSON.contributes;
    assert.ok(contributes, 'Expected extension packageJSON.contributes');

    const configProps = contributes.configuration?.properties || {};
    const enableCodeLensProp = configProps['autoit.debug.enableCodeLens'];
    assert.ok(
      enableCodeLensProp &&
        enableCodeLensProp.type === 'boolean' &&
        enableCodeLensProp.default === true,
      `Expected autoit.debug.enableCodeLens boolean setting defaulting to true, got: ${JSON.stringify(enableCodeLensProp)}`,
    );

    const breakpoints = Array.isArray(contributes.breakpoints) ? contributes.breakpoints : [];
    assert.ok(
      breakpoints.some(bp => bp && bp.language === 'autoit'),
      'Expected contributes.breakpoints to enable language "autoit"',
    );

    const debuggers = Array.isArray(contributes.debuggers) ? contributes.debuggers : [];
    const autoitDebugger = debuggers.find(d => d && d.type === 'autoit');
    assert.ok(autoitDebugger, 'Expected contributes.debuggers entry with type "autoit"');
    assert.ok(
      Array.isArray(autoitDebugger.languages) && autoitDebugger.languages.includes('autoit'),
      'Expected autoit debugger contribution to target language "autoit"',
    );

    const launchProps = autoitDebugger.configurationAttributes?.launch?.properties || {};
    const expectedLaunchProps = [
      'program',
      'args',
      'entryFunction',
      'entryArgs',
      'cwd',
      'aiPath',
      'useX64',
      'includePaths',
      'stopOnEntry',
      'justMyCode',
      'runAsAdmin',
      'expectElevation',
      'followElevation',
      'elevationTimeoutMs',
      'outputCodePage',
    ];
    for (const prop of expectedLaunchProps) {
      assert.ok(
        Object.prototype.hasOwnProperty.call(launchProps, prop),
        `Expected autoit launch configuration attribute "${prop}"`,
      );
    }

    const keybindings = Array.isArray(contributes.keybindings) ? contributes.keybindings : [];
    const runScriptF5 = keybindings.find(
      kb => kb && kb.command === 'autoit.runScript' && String(kb.key).toLowerCase() === 'f5',
    );
    assert.ok(runScriptF5, 'Expected F5 keybinding for autoit.runScript');
    assert.ok(
      String(runScriptF5.when).includes('!inDebugMode') &&
        String(runScriptF5.when).includes('!autoit.hasBreakpoints'),
      `Expected smart F5 when clause with !inDebugMode && !autoit.hasBreakpoints, got: ${runScriptF5.when}`,
    );

    const testBreakpoint = new vscode.SourceBreakpoint(
      new vscode.Location(mainUri, new vscode.Position(0, 0)),
    );
    vscode.debug.addBreakpoints([testBreakpoint]);
    try {
      assert.ok(
        vscode.debug.breakpoints.length > 0,
        'Expected VS Code to register SourceBreakpoint for .au3 document',
      );
    } finally {
      vscode.debug.removeBreakpoints([testBreakpoint]);
    }

    console.log('[e2e] PASS (13/14): Debugger contribution, 15 launch attributes, autoit.debug.enableCodeLens, debug commands, smart F5 rule, and breakpoint registration verified');
  }

  // 14. Function CodeLens (Debug Func / Breakpoint) and quick breakpoint toggling
  {
    const localHelperDeclLine = findPos(mainDoc, 'Func _LocalHelper').line;
    const localHelperFirstExecLine = findPos(mainDoc, 'Local $iRes = _AddNumbers').line;
    const demoMainDeclLine = findPos(mainDoc, 'Func _DemoMain').line;
    const demoMainFirstExecLine = findPos(mainDoc, 'Local $iVal = _LocalHelper').line;

    const lenses = await waitFor(
      'Function CodeLens items on main.au3',
      async () => {
        const res = await vscode.commands.executeCommand(
          'vscode.executeCodeLensProvider',
          mainUri,
        );
        return Array.isArray(res) && res.length >= 4 ? res : false;
      },
      12000,
      200,
    );

    const helperDebugLens = lenses.find(
      lens =>
        lens.range.start.line === localHelperDeclLine &&
        lens.command &&
        lens.command.command === 'autoit.debugFunction',
    );
    assert.ok(
      helperDebugLens,
      `Expected autoit.debugFunction CodeLens above Func _LocalHelper (line ${localHelperDeclLine})`,
    );
    assert.strictEqual(
      helperDebugLens.command.arguments?.[1]?.name,
      '_LocalHelper',
      'Expected _LocalHelper funcInfo argument on Debug Func CodeLens',
    );

    const helperBpLens = lenses.find(
      lens =>
        lens.range.start.line === localHelperDeclLine &&
        lens.command &&
        lens.command.command === 'autoit.toggleFunctionBreakpoint',
    );
    assert.ok(
      helperBpLens,
      `Expected autoit.toggleFunctionBreakpoint CodeLens above Func _LocalHelper (line ${localHelperDeclLine})`,
    );
    assert.strictEqual(
      helperBpLens.command.arguments?.[1],
      localHelperFirstExecLine,
      `Expected firstExecLine=${localHelperFirstExecLine} on _LocalHelper Breakpoint CodeLens`,
    );

    const demoDebugLens = lenses.find(
      lens =>
        lens.range.start.line === demoMainDeclLine &&
        lens.command &&
        lens.command.command === 'autoit.debugFunction',
    );
    assert.ok(
      demoDebugLens,
      `Expected autoit.debugFunction CodeLens above Func _DemoMain (line ${demoMainDeclLine})`,
    );

    const hasMainBpAtLine = line =>
      vscode.debug.breakpoints.some(
        bp =>
          bp instanceof vscode.SourceBreakpoint &&
          sameFile(bp.location.uri, mainUri) &&
          bp.location.range.start.line === line,
      );

    try {
      // Toggle breakpoint via CodeLens command and verify CodeLens switches to Remove Breakpoint.
      await vscode.commands.executeCommand(
        'autoit.toggleFunctionBreakpoint',
        mainUri,
        localHelperFirstExecLine,
      );
      await waitFor(
        'SourceBreakpoint added via autoit.toggleFunctionBreakpoint',
        () => hasMainBpAtLine(localHelperFirstExecLine),
        5000,
        100,
      );

      const updatedBpLens = await waitFor(
        'CodeLens switched to Remove Breakpoint',
        async () => {
          const updated = await vscode.commands.executeCommand(
            'vscode.executeCodeLensProvider',
            mainUri,
          );
          if (!Array.isArray(updated)) {
            return false;
          }
          const lens = updated.find(
            item =>
              item.range.start.line === localHelperDeclLine &&
              item.command &&
              item.command.command === 'autoit.toggleFunctionBreakpoint',
          );
          return lens && String(lens.command.title).includes('$(debug-breakpoint-disabled)')
            ? lens
            : false;
        },
        5000,
        150,
      );
      assert.ok(updatedBpLens, 'Expected Remove Breakpoint CodeLens after adding breakpoint');

      await vscode.commands.executeCommand(
        'autoit.toggleFunctionBreakpoint',
        mainUri,
        localHelperFirstExecLine,
      );
      await waitFor(
        'SourceBreakpoint removed via autoit.toggleFunctionBreakpoint',
        () => !hasMainBpAtLine(localHelperFirstExecLine),
        5000,
        100,
      );

      // Toggle breakpoint on active editor line via autoit.toggleBreakpoint.
      const cursorPos = new vscode.Position(demoMainFirstExecLine, 0);
      mainEditor.selection = new vscode.Selection(cursorPos, cursorPos);
      await vscode.commands.executeCommand('autoit.toggleBreakpoint');
      await waitFor(
        'SourceBreakpoint added via autoit.toggleBreakpoint',
        () => hasMainBpAtLine(demoMainFirstExecLine),
        5000,
        100,
      );
      await vscode.commands.executeCommand('autoit.toggleBreakpoint');
      await waitFor(
        'SourceBreakpoint removed via autoit.toggleBreakpoint',
        () => !hasMainBpAtLine(demoMainFirstExecLine),
        5000,
        100,
      );
    } finally {
      const leftover = vscode.debug.breakpoints.filter(
        bp => bp instanceof vscode.SourceBreakpoint && sameFile(bp.location.uri, mainUri),
      );
      if (leftover.length > 0) {
        vscode.debug.removeBreakpoints(leftover);
      }
    }

    console.log('[e2e] PASS (14/14): Function CodeLens (Debug Func / Breakpoint) and quick breakpoint toggling verified');
  }

  console.log('[e2e] ALL 14 REAL VS CODE VSIX E2E TESTS PASSED!');
}

module.exports = { run };
